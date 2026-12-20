package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/user/VLX_VisionBridge/internal/db"
	"github.com/user/VLX_VisionBridge/internal/models"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return isLocalOverlayOrigin(r.Header.Get("Origin"))
	},
}

// isLocalOverlayOrigin allows the local Chromium overlay (file:// sends empty
// or "null" Origin; local HTTP overlay server sends 127.0.0.1/localhost/[::1]).
func isLocalOverlayOrigin(origin string) bool {
	if origin == "" || origin == "null" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// sanitizeCSSColor ensures bgColor cannot break out of CSS declarations.
func sanitizeCSSColor(c string) string {
	c = strings.TrimSpace(c)
	if c == "" {
		return "black"
	}
	for _, r := range c {
		valid := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '#' || r == '(' || r == ')' || r == ',' ||
			r == '.' || r == '%' || r == ' ' || r == '-'
		if !valid {
			return "black"
		}
	}
	return c
}

// jsStringLiteral encodes s as a safe JavaScript string literal.
func jsStringLiteral(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// buildWebRTCHTML constructs the embedded WHEP WebRTC bridge page with safe
// peerConnection cleanup, ICE failure recovery, and encoded stream paths.
func buildWebRTCHTML(bgColor string) string {
	safeBg := sanitizeCSSColor(bgColor)
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <title>WebRTC Bridge</title>
    <style>
        * { margin: 0; padding: 0; box-sizing: border-box; }
        body, html { 
            width: 100vw; 
            height: 100vh; 
            overflow: hidden; 
            background: %s;
            display: flex;
            justify-content: center;
            align-items: center;
        }
        video { 
            width: 100%%; 
            height: 100%%; 
            object-fit: contain;
            border: none; 
            outline: none; 
        }
    </style>
</head>
<body>
    <video id="live-stream" autoplay playsinline></video>

    <script>
        const videoElement = document.getElementById('live-stream');

        const urlParams = new URLSearchParams(window.location.search);
        const streamName = urlParams.get('stream') || 'default_stream';
        const streamUser = urlParams.get('user') || 'visionbridge';
        const streamPass = urlParams.get('pass') || 'visionbridge';

        function applyVolume(v) {
            var vol = parseFloat(v);
            if (isNaN(vol)) return;
            videoElement.muted = (vol === 0);
            videoElement.volume = Math.min(Math.max(vol / 100.0, 0), 1);
        }
        var initialVolume = urlParams.get('vlx_volume');
        if (initialVolume !== null) applyVolume(initialVolume);

        window.addEventListener('message', function(event) {
            if (event.data && event.data.type === 'vlx-set-volume') {
                applyVolume(event.data.volume);
            }
        });

        const safeStreamPath = streamName
            .split('/')
            .filter(function(seg) { return seg && seg !== '.' && seg !== '..'; })
            .map(encodeURIComponent)
            .join('/') || 'default_stream';
        const whepUrl = 'http://127.0.0.1:8889/' + safeStreamPath + '/whep';

        let activePC = null;
        let retryTimer = null;
        let disconnectTimer = null;

        function closeActivePC() {
            if (disconnectTimer) {
                clearTimeout(disconnectTimer);
                disconnectTimer = null;
            }
            if (activePC) {
                try {
                    activePC.oniceconnectionstatechange = null;
                    activePC.ontrack = null;
                    activePC.close();
                } catch (e) {}
                activePC = null;
            }
        }

        function scheduleRetry(delayMs) {
            closeActivePC();
            if (retryTimer) {
                clearTimeout(retryTimer);
            }
            retryTimer = setTimeout(function() {
                retryTimer = null;
                initializeWebRTC();
            }, delayMs || 2000);
        }

        async function initializeWebRTC() {
            closeActivePC();
            const peerConnection = new RTCPeerConnection();
            activePC = peerConnection;

            try {
                peerConnection.addTransceiver('video', { direction: 'recvonly' });
                peerConnection.addTransceiver('audio', { direction: 'recvonly' });

                peerConnection.ontrack = (event) => {
                    if (activePC !== peerConnection) return;
                    if (event.streams && event.streams.length > 0) {
                        videoElement.srcObject = event.streams[0];
                    } else {
                        let stream = videoElement.srcObject;
                        if (!stream) {
                            stream = new MediaStream();
                        }
                        stream.addTrack(event.track);
                        videoElement.srcObject = stream;
                    }
                };

                peerConnection.oniceconnectionstatechange = () => {
                    if (activePC !== peerConnection) return;
                    const st = peerConnection.iceConnectionState;
                    if (st === 'connected' || st === 'completed') {
                        if (disconnectTimer) {
                            clearTimeout(disconnectTimer);
                            disconnectTimer = null;
                        }
                    } else if (st === 'failed' || st === 'closed') {
                        console.warn('WebRTC ICE state:', st, '- reconnecting...');
                        scheduleRetry(2000);
                    } else if (st === 'disconnected') {
                        if (!disconnectTimer) {
                            disconnectTimer = setTimeout(() => {
                                disconnectTimer = null;
                                if (activePC === peerConnection &&
                                    (peerConnection.iceConnectionState === 'disconnected' ||
                                     peerConnection.iceConnectionState === 'failed' ||
                                     peerConnection.iceConnectionState === 'closed')) {
                                    console.warn('WebRTC ICE remained disconnected - reconnecting...');
                                    scheduleRetry(2000);
                                }
                            }, 3000);
                        }
                    }
                };

                const offer = await peerConnection.createOffer();
                await peerConnection.setLocalDescription(offer);

                await new Promise((resolve) => {
                    if (peerConnection.iceGatheringState === 'complete') {
                        resolve();
                        return;
                    }
                    const timer = setTimeout(() => {
                        peerConnection.removeEventListener('icegatheringstatechange', checkState);
                        resolve();
                    }, 3000);
                    const checkState = () => {
                        if (peerConnection.iceGatheringState === 'complete') {
                            clearTimeout(timer);
                            peerConnection.removeEventListener('icegatheringstatechange', checkState);
                            resolve();
                        }
                    };
                    peerConnection.addEventListener('icegatheringstatechange', checkState);
                });

                const response = await fetch(whepUrl, {
                    method: 'POST',
                    headers: {
                        'Content-Type': 'application/sdp',
                        'Authorization': 'Basic ' + btoa(streamUser + ':' + streamPass)
                    },
                    body: peerConnection.localDescription.sdp
                });

                if (!response.ok) {
                    console.error('Failed to connect to MediaMTX WebRTC API:', response.status);
                    scheduleRetry(2000);
                    return;
                }

                const answerSdp = await response.text();
                if (activePC !== peerConnection) return;
                await peerConnection.setRemoteDescription(
                    new RTCSessionDescription({ type: 'answer', sdp: answerSdp })
                );
            } catch (err) {
                console.error('WebRTC initialization failed:', err);
                scheduleRetry(2000);
            }
        }

        window.addEventListener('beforeunload', closeActivePC);
        initializeWebRTC();
    </script>
</body>
</html>`, safeBg)
}

type tailBuffer struct {
	buf []byte
	mu  sync.Mutex
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	const maxLen = 4096
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxLen {
		t.buf = t.buf[len(t.buf)-maxLen:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

type RetryTracker struct {
	ConsecutiveCrashes int
	LastCrash          time.Time
}

type ProcessManager struct {
	cmd             *exec.Cmd
	config          *models.Config
	db              *sql.DB
	ctx             context.Context
	cancel          context.CancelFunc
	mu              sync.Mutex
	cond            *sync.Cond
	isRunning       bool
	intentionalStop bool
	overlayCmds     map[int]*exec.Cmd
	retries         map[string]*RetryTracker
	wsClients       map[*websocket.Conn]bool
	wsMutex         sync.Mutex
	overlayServer   *http.Server
}

func overlayHTMLPath() string {
	cfgPath := resolveConfigPath()
	etcDir := filepath.Dir(cfgPath)
	baseDir := filepath.Dir(etcDir)
	if filepath.Base(etcDir) == "etc" && baseDir != "." && baseDir != "/" {
		return filepath.Join(baseDir, "var", "overlay.html")
	}
	return "/opt/VLX_VisionBridge/var/overlay.html"
}

func NewProcessManager(dbConn *sql.DB) *ProcessManager {
	pm := &ProcessManager{
		db:          dbConn,
		overlayCmds: make(map[int]*exec.Cmd),
		retries:     make(map[string]*RetryTracker),
		wsClients:   make(map[*websocket.Conn]bool),
	}
	pm.cond = sync.NewCond(&pm.mu)
	return pm
}

// startOverlayServer initializes the dynamic HTTP/WebSocket server based on configuration parameters.
func (pm *ProcessManager) startOverlayServer(cfg *models.Config) {
	pm.mu.Lock()
	oldSrv := pm.overlayServer
	pm.overlayServer = nil
	pm.mu.Unlock()
	if oldSrv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = oldSrv.Shutdown(shutCtx)
		shutCancel()
	}

	if !cfg.Input.OverlayServerActive {
		log.Println("Overlay Web Server is disabled in configuration. Falling back to strict file:// protocols.")
		return
	}

	port := cfg.Input.OverlayServerPort
	if port <= 0 {
		port = 50051
	}

	mediaPath := cfg.Input.MediaFolderPath
	if mediaPath == "" {
		mediaPath = "/opt/VLX_VisionBridge/media"
	}

	mux := http.NewServeMux()

	// 1. HOSTING HTML OVERLAY
	mux.HandleFunc("/overlay", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		http.ServeFile(w, r, overlayHTMLPath())
	})

	// 2. HOSTING SECURE MEDIA DIRECTORY
	mux.Handle("/media/", http.StripPrefix("/media/", http.FileServer(http.Dir(mediaPath))))

	// 3. WEBSOCKET CONTROL PLANE
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("WebSocket upgrade protocol failed: %v", err)
			return
		}

		pm.wsMutex.Lock()
		if pm.wsClients == nil {
			pm.wsClients = make(map[*websocket.Conn]bool)
		}
		pm.wsClients[c] = true
		pm.wsMutex.Unlock()

		defer func() {
			pm.wsMutex.Lock()
			delete(pm.wsClients, c)
			pm.wsMutex.Unlock()
			c.Close()
		}()

		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				break
			}

			var req map[string]string
			if json.Unmarshal(msg, &req) == nil && req["action"] == "hello" {
				pm.mu.Lock()
				currentCfg := pm.config
				pm.mu.Unlock()
				if currentCfg != nil {
					syncMsg := pm.buildSyncMessage(currentCfg)
					pm.wsMutex.Lock()
					_ = c.WriteJSON(syncMsg)
					pm.wsMutex.Unlock()
				}
			}
		}
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	pm.mu.Lock()
	pm.overlayServer = srv
	pm.mu.Unlock()

	go func() {
		log.Printf("Starting internal HTTP/WebSocket Control Server on %s (Media Root: %s)", srv.Addr, mediaPath)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("Internal Server initialization failed: %v", err)
		}
	}()
}

func (pm *ProcessManager) Start(ctx context.Context, config *models.Config) error {
	pm.mu.Lock()
	if pm.isRunning {
		pm.mu.Unlock()
		return fmt.Errorf("process manager is already running")
	}

	pm.config = config
	pm.ctx, pm.cancel = context.WithCancel(ctx)
	pm.isRunning = true
	pm.mu.Unlock()

	pm.startOverlayServer(config)
	go pm.monitor()
	go pm.StartConnectorListener()
	go pm.SyncAllEgress(pm.ctx)

	return nil
}

func (pm *ProcessManager) Stop() {
	pm.mu.Lock()
	if !pm.isRunning {
		pm.mu.Unlock()
		return
	}
	pm.isRunning = false
	pm.intentionalStop = true

	overlaySrv := pm.overlayServer
	pm.overlayServer = nil

	if pm.cmd != nil && pm.cmd.Process != nil {
		log.Println("Signaling GStreamer pipeline to terminate gracefully...")
		_ = pm.cmd.Process.Signal(syscall.SIGTERM)
	}

	if pm.cancel != nil {
		pm.cancel()
	}
	if pm.cond != nil {
		pm.cond.Broadcast()
	}

	for id, overlayCmd := range pm.overlayCmds {
		if overlayCmd != nil && overlayCmd.Process != nil {
			log.Printf("Signaling background process %d to terminate...", id)
			_ = overlayCmd.Process.Signal(syscall.SIGTERM)
		}
	}

	pm.mu.Unlock()

	if overlaySrv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = overlaySrv.Shutdown(shutCtx)
		shutCancel()
	}

	// Stop the isolated PulseAudio daemon started by startEnvironment (best effort).
	paKill := exec.Command("pulseaudio", "--kill")
	paKill.Env = append(os.Environ(), "PULSE_SERVER=unix:/tmp/pulse-visionbridge/native")
	_ = paKill.Run()
}

func (pm *ProcessManager) ResolvePath(basePath string) []string {
	if basePath == "" {
		return nil
	}
	if strings.HasPrefix(basePath, "http://") || strings.HasPrefix(basePath, "https://") {
		return []string{basePath}
	}

	info, err := os.Stat(basePath)
	if err != nil || !info.IsDir() {
		return []string{basePath}
	}

	var files []string
	entries, err := os.ReadDir(basePath)
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				lower := strings.ToLower(e.Name())
				if strings.HasSuffix(lower, ".mp4") || strings.HasSuffix(lower, ".webm") ||
					strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") ||
					strings.HasSuffix(lower, ".html") {
					files = append(files, filepath.Join(basePath, e.Name()))
				}
			}
		}
	}
	return files
}

func buildLayerStyle(zIndex int, width, height, x, y *int) string {
	style := fmt.Sprintf("z-index: %d; position: absolute; ", zIndex)
	if x != nil {
		style += fmt.Sprintf("left: %dpx; ", *x)
	} else {
		style += "left: 0; "
	}
	if y != nil {
		style += fmt.Sprintf("top: %dpx; ", *y)
	} else {
		style += "top: 0; "
	}
	if width != nil {
		style += fmt.Sprintf("width: %dpx; ", *width)
	} else {
		style += "width: 100%%; "
	}
	if height != nil {
		style += fmt.Sprintf("height: %dpx; ", *height)
	} else {
		style += "height: 100%%; "
	}
	return style
}

func (pm *ProcessManager) startEnvironment(resWidth, resHeight string) {
	if _, exists := pm.overlayCmds[100]; !exists {
		xvfbCmd := exec.Command("Xvfb", ":99", "-screen", "0", fmt.Sprintf("%sx%sx24", resWidth, resHeight), "-ac", "-nolisten", "tcp")
		if err := xvfbCmd.Start(); err != nil {
			log.Printf("Xvfb daemon may already be running: %v", err)
		} else {
			log.Printf("Initialized Xvfb on display :99 (%sx%s)", resWidth, resHeight)
			pm.overlayCmds[100] = xvfbCmd
			go func(c *exec.Cmd) {
				_ = c.Wait()
				pm.mu.Lock()
				if pm.overlayCmds[100] == c {
					delete(pm.overlayCmds, 100)
				}
				pm.mu.Unlock()
			}(xvfbCmd)
			time.Sleep(1 * time.Second)
		}
	}

	os.MkdirAll("/tmp/pulse-visionbridge", 0755)
	pulseCmd := exec.Command("pulseaudio", 
		"-D", 
		"--exit-idle-time=-1", 
		"-n", 
		"--load=module-native-protocol-unix auth-anonymous=1 socket=/tmp/pulse-visionbridge/native",
		"--load=module-null-sink sink_name=VisionBridgeSink",
	)
	
	if err := pulseCmd.Run(); err != nil {
		log.Printf("Isolated PulseAudio instance is currently active.")
	} else {
		log.Println("Isolated PulseAudio instance successfully initialized for software loopback.")
	}
}

func (pm *ProcessManager) manageOverlays(cfg *models.Config) {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	activeOverlays := make(map[int]bool)
	activeOverlays[100] = true // Preserve Xvfb execution state

	if cfg.Input.ChromiumSource.Active {
		activeOverlays[99] = true

		shouldStart := true
		if cmd, exists := pm.overlayCmds[99]; exists && cmd != nil && cmd.ProcessState == nil {
			shouldStart = false
		}

		if shouldStart {
			bgColor := cfg.Input.BgColor
			if bgColor == "" {
				bgColor = "black"
			}

			carouselDelayMs := 5000
			if cfg.Input.CarouselDelay > 0 {
				carouselDelayMs = cfg.Input.CarouselDelay * 1000
			}

			// Carousel ordering mode injected into the overlay JS.
			// true  = shuffle-bag (random, no repeats until the folder is exhausted)
			// false = deterministic natural/alphabetical order
			carouselShuffleJS := "false"
			if cfg.Input.CarouselShuffle {
				carouselShuffleJS = "true"
			}

			overlayPort := cfg.Input.OverlayServerPort
			if overlayPort <= 0 {
				overlayPort = 50051
			}

			mediaBasePath := cfg.Input.MediaFolderPath
			if mediaBasePath == "" {
				mediaBasePath = "/opt/VLX_VisionBridge/media"
			}

			resParts := strings.Split(cfg.Input.Resolution, "x")
			resWidth := "1920"
			resHeight := "1080"
			if len(resParts) == 2 {
				resWidth = resParts[0]
				resHeight = resParts[1]
			}

			pm.startEnvironment(resWidth, resHeight)

			bgColor = sanitizeCSSColor(bgColor)
			webrtcHtmlContent := buildWebRTCHTML(bgColor)
			if err := os.MkdirAll(mediaBasePath, 0755); err == nil {
				webrtcFilePath := filepath.Join(mediaBasePath, "webrtc.html")
				os.WriteFile(webrtcFilePath, []byte(webrtcHtmlContent), 0644)
			}

			htmlContent := `<!DOCTYPE html>
<html>
<head>
<title>VisionBridge</title>
<style>
  * { margin: 0; padding: 0; overflow: hidden; box-sizing: border-box; }
  body { margin: 0; padding: 0; overflow: hidden; background: ` + bgColor + `; width: 100vw; height: 100vh; position: relative; }
</style>
</head>
<body>
  <div id="z0"></div><div id="z1"></div><div id="z2"></div><div id="z3"></div><div id="z4"></div>
  <div id="z5"></div><div id="z6"></div><div id="z7"></div><div id="z8"></div><div id="z9"></div>
  <div id="z10"></div><div id="z11"></div><div id="z12"></div>

  <script>
    var carousels = {};
    var serverPort = ` + strconv.Itoa(overlayPort) + `;
    var mediaBasePath = ` + jsStringLiteral(mediaBasePath) + `;
    var carouselShuffle = ` + carouselShuffleJS + `;

    // Encode each path segment individually so special characters (#, ?, &,
    // spaces, parentheses, unicode, ...) are escaped safely, while the '/'
    // separators are preserved. encodeURI alone leaves #, ? and & intact,
    // which breaks filenames containing them.
	function encodePathSegments(p) {
	    var queryIdx = p.indexOf('?');
	    var pathPart = queryIdx === -1 ? p : p.substring(0, queryIdx);
	    var queryPart = queryIdx === -1 ? '' : p.substring(queryIdx); // keeps leading '?'
	
	    var encodedPath = pathPart.split('/').map(function(seg) {
	        return encodeURIComponent(seg);
	    }).join('/');
	
	    return encodedPath + queryPart;
	}

    // Natural / human sort comparator: "img2.png" sorts before "img10.png".
    // Case-insensitive; splits each name into numeric and text chunks and
    // compares numeric chunks by value rather than lexicographically.
    function naturalCompare(a, b) {
        var ax = [], bx = [];
        String(a).toLowerCase().replace(/(\d+)|(\D+)/g, function(_, num, str) {
            ax.push([num === undefined ? Infinity : parseInt(num, 10), str || '']);
        });
        String(b).toLowerCase().replace(/(\d+)|(\D+)/g, function(_, num, str) {
            bx.push([num === undefined ? Infinity : parseInt(num, 10), str || '']);
        });
        while (ax.length && bx.length) {
            var an = ax.shift(), bn = bx.shift();
            var d = an[0] - bn[0] || an[1].localeCompare(bn[1]);
            if (d) return d;
        }
        return ax.length - bx.length;
    }

    // Fisher-Yates in-place shuffle.
    function shuffleInPlace(arr) {
        for (var i = arr.length - 1; i > 0; i--) {
            var j = Math.floor(Math.random() * (i + 1));
            var t = arr[i]; arr[i] = arr[j]; arr[j] = t;
        }
        return arr;
    }

    // Build a fresh shuffled "bag" of indices for a carousel. Guarantees every
    // file plays once before any repeats, and avoids a repeat across the seam
    // when a new bag is generated.
    function buildBag(c) {
        var idx = [];
        for (var i = 0; i < c.files.length; i++) idx.push(i);
        shuffleInPlace(idx);
        if (c.lastIndex !== undefined && idx.length > 1 && idx[0] === c.lastIndex) {
            var t = idx[0]; idx[0] = idx[1]; idx[1] = t;
        }
        c.bag = idx;
        c.bagPos = 0;
    }

    // Pick the next index for a carousel, honoring the shuffle/sequential mode.
    function nextIndex(c) {
        if (carouselShuffle) {
            if (!c.bag || c.bagPos >= c.bag.length) buildBag(c);
            var index = c.bag[c.bagPos++];
            c.lastIndex = index;
            return index;
        }
        // Sequential mode: step through the (already natural-sorted) list, wrap around.
        var next = (c.lastIndex === undefined) ? 0 : (c.lastIndex + 1) % c.files.length;
        c.lastIndex = next;
        return next;
    }

    function createMediaElement(path, volume) {
        var lower = path.toLowerCase();
        var isVideo = lower.endsWith('.mp4') || lower.endsWith('.webm');
        var isImg = lower.endsWith('.png') || lower.endsWith('.jpg') || lower.endsWith('.jpeg');
        var el;

        if (isVideo) {
            el = document.createElement('video');
            el.autoplay = true;
            el.playsInline = true;
        } else if (isImg) {
            el = document.createElement('img');
        } else {
            el = document.createElement('iframe');
            el.allow = "autoplay; camera; microphone; display-capture";
            el.setAttribute("allowtransparency", "true");
            el.frameBorder = "0";
        }

        if (volume !== undefined && volume !== null && el.tagName !== 'IFRAME') {
            var v = parseFloat(volume);
            if (v === 0) {
                el.muted = true;
            } else {
                el.muted = false;
                el.volume = v / 100.0;
            }
        }
        
        // Smart URL Resolution: Dynamically routes requested files through the local HTTP server
        if (path.startsWith('http://') || path.startsWith('https://')) {
            el.src = path;
        } else {
            var qIdx = path.indexOf('?');
            var rawPath = qIdx === -1 ? path : path.substring(0, qIdx);
            var querySuffix = qIdx === -1 ? '' : path.substring(qIdx);
            var cleanBase = mediaBasePath.replace(/\/+$/, '');
            if (rawPath === cleanBase || rawPath.startsWith(cleanBase + '/')) {
                var relativePath = rawPath.substring(cleanBase.length);
                if (relativePath.startsWith('/')) relativePath = relativePath.substring(1);
                el.src = 'http://127.0.0.1:' + serverPort + '/media/' + encodePathSegments(relativePath) + querySuffix;
            } else if (!rawPath.startsWith('/')) {
                // Relative paths (e.g. "webrtc.html?stream=cameraman_01") resolve under /media/
                el.src = 'http://127.0.0.1:' + serverPort + '/media/' + encodePathSegments(rawPath) + querySuffix;
            } else {
                // Fallback (absolute path outside mediaBasePath)
                el.src = 'file://' + encodePathSegments(rawPath) + querySuffix;
            }
        }

        // Forward volume into HTML-based layers (webrtc.html, overlay pages) that can't be
        // controlled from outside their frame via .volume/.muted. Initial value travels via
        // a query param (survives loads); live updates travel via postMessage once loaded.
        if (el.tagName === 'IFRAME' && volume !== undefined && volume !== null) {
            var ifrVol = parseFloat(volume);
            var sep = el.src.indexOf('?') === -1 ? '?' : '&';
            el.src = el.src + sep + 'vlx_volume=' + ifrVol;
            el.addEventListener('load', function() {
                try {
                    el.contentWindow.postMessage({ type: 'vlx-set-volume', volume: ifrVol }, '*');
                } catch (e) {}
            });
        }

        el.style.width = '100%';
        el.style.height = '100%';
        el.style.border = 'none';
        el.style.objectFit = 'fill';
        el.style.position = 'absolute';
        
        return el;
    }

    var activeLayerFiles = {};

    function applyLayerVolume(layerId, volume) {
        if (volume === undefined || volume === null) return;
        var vol = parseFloat(volume);
        if (isNaN(vol)) return;
        if (carousels[layerId]) {
            carousels[layerId].volume = vol;
        }
        var container = document.getElementById(layerId);
        if (container && container.firstElementChild) {
            var child = container.firstElementChild;
            if (child.tagName === 'IFRAME') {
                try {
                    child.contentWindow.postMessage({ type: 'vlx-set-volume', volume: vol }, '*');
                } catch (e) {}
            } else {
                child.volume = vol / 100.0;
                child.muted = (vol === 0);
            }
        }
    }

    function stopLayer(layerId) {
        delete activeLayerFiles[layerId];
        var container = document.getElementById(layerId);
        if (!container) return;
        container.style.display = 'none';
        container.innerHTML = '';
        if (carousels[layerId]) {
            clearTimeout(carousels[layerId].timer);
            delete carousels[layerId];
        }
    }

    function playLayer(layerId, files, volume) {
        stopLayer(layerId);
        var container = document.getElementById(layerId);
        if (!container || !files || files.length === 0) return;
        activeLayerFiles[layerId] = JSON.stringify(files);
        container.style.display = 'block';

        if (files.length === 1) {
            var el = createMediaElement(files[0], volume);
            if (el.tagName === 'VIDEO') el.loop = true;
            container.appendChild(el);
        } else {
            var ordered = files.slice();
            if (!carouselShuffle) ordered.sort(naturalCompare); // deterministic human-numeric order
            carousels[layerId] = { files: ordered, bag: null, bagPos: 0, lastIndex: undefined, timer: null, volume: volume };
            carousels[layerId].index = nextIndex(carousels[layerId]);
            playNextCarousel(layerId);
        }
    }

    function playNextCarousel(layerId) {
        var c = carousels[layerId];
        if (!c) return;
        var container = document.getElementById(layerId);
        container.innerHTML = ''; 

        var path = c.files[c.index];
        var el = createMediaElement(path, c.volume);
        container.appendChild(el);

		if (el.tagName === 'VIDEO') {
            el.onended = function() {
                c.timer = setTimeout(function() {
                    c.index = nextIndex(c);
                    playNextCarousel(layerId);
                }, ` + strconv.Itoa(carouselDelayMs) + `);
            };
            el.onerror = function() {
                c.timer = setTimeout(function() {
                    c.index = nextIndex(c);
                    playNextCarousel(layerId);
                }, ` + strconv.Itoa(carouselDelayMs) + `);
            };
        } else {
            c.timer = setTimeout(function() {
                c.index = nextIndex(c);
                playNextCarousel(layerId);
            }, ` + strconv.Itoa(carouselDelayMs) + `);
        }
    }

    function connectWS() {
        var ws = new WebSocket('ws://127.0.0.1:' + serverPort + '/ws');
        ws.onopen = function() {
            ws.send(JSON.stringify({action: "hello"}));
        };
        ws.onmessage = function(event) {
            try {
                var msg = JSON.parse(event.data);
                if (msg.action === 'sync') {
                    document.body.style.backgroundColor = msg.bgColor;
                    msg.layers.forEach(function(l) {
                        var container = document.getElementById(l.id);
                        if (container) {
                            container.style.cssText = l.style;
                        }
                        if (l.active) {
                            var sig = JSON.stringify(l.files || []);
                            if (activeLayerFiles[l.id] === sig && container && container.firstElementChild) {
                                container.style.display = 'block';
                                applyLayerVolume(l.id, l.volume);
                            } else {
                                playLayer(l.id, l.files, l.volume);
                            }
                        } else {
                            stopLayer(l.id);
                        }
                    });
                } else if (msg.action === "play" && msg.files) {
                    playLayer(msg.layer, msg.files, msg.volume);
                } else if (msg.action === "hide") {
                    stopLayer(msg.layer);
                } else if (msg.action === "volume" && msg.volume !== undefined) {
                    applyLayerVolume(msg.layer, msg.volume);
                }
            } catch(e) {
                console.error('WebSocket payload parsing error:', e);
            }
        };
        ws.onclose = function() {
            setTimeout(connectWS, 2000);
        };
    }
    
    connectWS();
  </script>
</body>
</html>`

			htmlPath := overlayHTMLPath()
			if err := os.MkdirAll(filepath.Dir(htmlPath), 0750); err == nil {
				if writeErr := os.WriteFile(htmlPath, []byte(htmlContent), 0644); writeErr != nil {
					log.Printf("Failed to generate overlay HTML artifact: %v", writeErr)
				}
			}

			log.Printf("Initializing Chromium browser natively on Xvfb Display :99")

			var fileURL string
			var cmdArgs []string

			cmdArgs = append(cmdArgs,
				"--kiosk",
				"--disable-infobars",
				"--disable-extensions",
				"--window-position=0,0",
				fmt.Sprintf("--window-size=%s,%s", resWidth, resHeight),
				"--autoplay-policy=no-user-gesture-required",
				"--disable-dev-shm-usage",
				"--no-sandbox",
				"--allow-file-access-from-files",
				"--disable-web-security",
				"--allow-running-insecure-content",
				"--force-device-scale-factor=1",
			)

			if cfg.Input.OverlayServerActive {
				fileURL = fmt.Sprintf("http://127.0.0.1:%d/overlay", overlayPort)
				cmdArgs = append(cmdArgs, fileURL)
			} else {
				fileURL = "file://" + htmlPath
				cmdArgs = append(cmdArgs, fileURL)
			}

			chromeBin, err := exec.LookPath("chromium")
			if err != nil {
				chromeBin, err = exec.LookPath("chromium-browser")
				if err != nil {
					log.Printf("Chromium browser executable not found in system path.")
					return
				}
			}

			cmd := exec.Command(chromeBin, cmdArgs...)
			cmd.Env = append(os.Environ(), "DISPLAY=:99", "PULSE_SERVER=unix:/tmp/pulse-visionbridge/native")

			err = cmd.Start()
			if err != nil {
				log.Printf("Failed to execute Chromium browser: %v", err)
			} else {
				pm.overlayCmds[99] = cmd
				go pm.monitorChromium(cmd)
			}
		}
	}

	for id, cmd := range pm.overlayCmds {
		if !activeOverlays[id] {
			if cmd != nil && cmd.Process != nil {
				log.Printf("Terminating overlay process for layer ID %d...", id)
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
			delete(pm.overlayCmds, id)
		}
	}
}

func (pm *ProcessManager) monitorChromium(cmd *exec.Cmd) {
	err := cmd.Wait()

	pm.mu.Lock()
	if !pm.isRunning || pm.ctx == nil || pm.ctx.Err() != nil {
		pm.mu.Unlock()
		return
	}

	if currentCmd, exists := pm.overlayCmds[99]; !exists || currentCmd != cmd {
		pm.mu.Unlock()
		return
	}
	delete(pm.overlayCmds, 99)
	ctx := pm.ctx
	pm.mu.Unlock()

	log.Printf("Chromium browser process exited unexpectedly: %v. Scheduling restart in 2s...", err)
	if pm.db != nil {
		_ = db.LogStreamEvent(pm.db, "crash", fmt.Sprintf("Chromium browser crashed: %v", err))
	}

	timer := time.NewTimer(2 * time.Second)
	select {
	case <-ctx.Done():
		timer.Stop()
		return
	case <-timer.C:
	}

	pm.mu.Lock()
	shouldRestart := pm.isRunning && pm.ctx != nil && pm.ctx.Err() == nil &&
		pm.config != nil && pm.config.Input.ChromiumSource.Active
	cfg := pm.config
	pm.mu.Unlock()

	if shouldRestart {
		log.Println("Auto-restarting Chromium overlay browser after crash...")
		pm.manageOverlays(cfg)
	}
}

func (pm *ProcessManager) UpdateFilter(config *models.Config) {
	pm.mu.Lock()
	pm.config = config
	pm.mu.Unlock()

	// Push the new layer state (including volumes) to the live overlay so a
	// filter-only change applies without a pipeline restart.
	pm.broadcastWSMessage(pm.buildSyncMessage(config))
}

func (pm *ProcessManager) buildSyncMessage(cfg *models.Config) map[string]interface{} {
	type LayerState struct {
		ID     string   `json:"id"`
		Active bool     `json:"active"`
		Files  []string `json:"files"`
		Volume *int     `json:"volume"`
		Style  string   `json:"style"`
	}

	cs := cfg.Input.ChromiumSource
	bgColor := cfg.Input.BgColor
	if bgColor == "" {
		bgColor = "black"
	}

	return map[string]interface{}{
		"action":  "sync",
		"bgColor": bgColor,
		"layers": []LayerState{
			{ID: "z0", Active: cs.Z0Active, Files: pm.ResolvePath(cs.Z0Path), Volume: cs.Z0Volume, Style: buildLayerStyle(0, cs.Z0Width, cs.Z0Height, cs.Z0X, cs.Z0Y)},
			{ID: "z1", Active: cs.Z1Active, Files: pm.ResolvePath(cs.Z1Path), Volume: cs.Z1Volume, Style: buildLayerStyle(1, cs.Z1Width, cs.Z1Height, cs.Z1X, cs.Z1Y)},
			{ID: "z2", Active: cs.Z2Active, Files: pm.ResolvePath(cs.Z2Path), Volume: cs.Z2Volume, Style: buildLayerStyle(2, cs.Z2Width, cs.Z2Height, cs.Z2X, cs.Z2Y)},
			{ID: "z3", Active: cs.Z3Active, Files: pm.ResolvePath(cs.Z3Path), Volume: cs.Z3Volume, Style: buildLayerStyle(3, cs.Z3Width, cs.Z3Height, cs.Z3X, cs.Z3Y)},
			{ID: "z4", Active: cs.Z4Active, Files: pm.ResolvePath(cs.Z4Path), Volume: cs.Z4Volume, Style: buildLayerStyle(4, cs.Z4Width, cs.Z4Height, cs.Z4X, cs.Z4Y)},
			{ID: "z5", Active: cs.Z5Active, Files: pm.ResolvePath(cs.Z5Path), Volume: cs.Z5Volume, Style: buildLayerStyle(5, cs.Z5Width, cs.Z5Height, cs.Z5X, cs.Z5Y)},
			{ID: "z6", Active: cs.Z6Active, Files: pm.ResolvePath(cs.Z6Path), Volume: cs.Z6Volume, Style: buildLayerStyle(6, cs.Z6Width, cs.Z6Height, cs.Z6X, cs.Z6Y)},
			{ID: "z7", Active: cs.Z7Active, Files: pm.ResolvePath(cs.Z7Path), Volume: cs.Z7Volume, Style: buildLayerStyle(7, cs.Z7Width, cs.Z7Height, cs.Z7X, cs.Z7Y)},
			{ID: "z8", Active: cs.Z8Active, Files: pm.ResolvePath(cs.Z8Path), Volume: cs.Z8Volume, Style: buildLayerStyle(8, cs.Z8Width, cs.Z8Height, cs.Z8X, cs.Z8Y)},
			{ID: "z9", Active: cs.Z9Active, Files: pm.ResolvePath(cs.Z9Path), Volume: cs.Z9Volume, Style: buildLayerStyle(9, cs.Z9Width, cs.Z9Height, cs.Z9X, cs.Z9Y)},
			{ID: "z10", Active: cs.Z10Active, Files: pm.ResolvePath(cs.Z10Path), Volume: cs.Z10Volume, Style: buildLayerStyle(10, cs.Z10Width, cs.Z10Height, cs.Z10X, cs.Z10Y)},
			{ID: "z11", Active: cs.Z11Active, Files: pm.ResolvePath(cs.Z11Path), Volume: cs.Z11Volume, Style: buildLayerStyle(11, cs.Z11Width, cs.Z11Height, cs.Z11X, cs.Z11Y)},
			{ID: "z12", Active: cs.Z12Active, Files: pm.ResolvePath(cs.Z12Path), Volume: cs.Z12Volume, Style: buildLayerStyle(12, cs.Z12Width, cs.Z12Height, cs.Z12X, cs.Z12Y)},
		},
	}
}

// UpdateConfig evaluates runtime modifications and propagates them correctly.
// When structural GStreamer pipeline settings change (Output.*, Input.Resolution,
// Input.Framerate, Input.ChromiumSource.Active), any active gst-launch-1.0
// process is signaled to terminate so monitor() immediately relaunches it with
// the new arguments.
func (pm *ProcessManager) UpdateConfig(config *models.Config) {
	pm.mu.Lock()

	restartServer := false
	restartPipeline := false
	restartChromium := false
	restartXvfb := false
	if pm.config == nil ||
		pm.config.Input.OverlayServerActive != config.Input.OverlayServerActive ||
		pm.config.Input.OverlayServerPort != config.Input.OverlayServerPort ||
		pm.config.Input.MediaFolderPath != config.Input.MediaFolderPath {
		restartServer = true
	}

	if pm.config != nil && config != nil {
		if pm.config.Input.Resolution != config.Input.Resolution {
			restartXvfb = true
			restartChromium = true
		}
		if pm.config.Input.CarouselDelay != config.Input.CarouselDelay ||
			pm.config.Input.CarouselShuffle != config.Input.CarouselShuffle ||
			pm.config.Input.ChromiumSource.Active != config.Input.ChromiumSource.Active {
			restartChromium = true
		}
		if pm.config.Input.Resolution != config.Input.Resolution ||
			pm.config.Input.Framerate != config.Input.Framerate ||
			pm.config.Input.ChromiumSource.Active != config.Input.ChromiumSource.Active ||
			pm.config.Output.Active != config.Output.Active ||
			pm.config.Output.Resolution != config.Output.Resolution ||
			pm.config.Output.FPS != config.Output.FPS ||
			pm.config.Output.VideoBitrate != config.Output.VideoBitrate ||
			pm.config.Output.VideoPreset != config.Output.VideoPreset ||
			pm.config.Output.VideoTune != config.Output.VideoTune ||
			pm.config.Output.AudioBitrate != config.Output.AudioBitrate ||
			pm.config.Output.AudioSampleRate != config.Output.AudioSampleRate ||
			strings.Join(pm.config.Output.Destinations, "|") != strings.Join(config.Output.Destinations, "|") {
			restartPipeline = true
		}
	}

	pm.config = config

	if restartXvfb {
		if xvfb, exists := pm.overlayCmds[100]; exists && xvfb != nil && xvfb.Process != nil {
			_ = xvfb.Process.Signal(syscall.SIGTERM)
			delete(pm.overlayCmds, 100)
		}
	}

	if restartPipeline && pm.cmd != nil && pm.cmd.Process != nil {
		log.Println("Structural GStreamer parameters changed. Restarting active GStreamer process...")
		pm.intentionalStop = true
		_ = pm.cmd.Process.Signal(syscall.SIGTERM)
	}

	if pm.cond != nil {
		pm.cond.Broadcast()
	}
	pm.mu.Unlock()

	if restartServer {
		log.Println("Core Overlay Server settings modified. Initiating warm restart of Control Server...")
		pm.startOverlayServer(config)
		pm.ReloadChromium()
	} else if restartChromium {
		pm.ReloadChromium()
	} else {
		syncMsg := pm.buildSyncMessage(config)
		pm.broadcastWSMessage(syncMsg)
		log.Println("Configuration successfully updated. Overlay layers synchronized dynamically via WebSocket.")
	}
}

type monitorAction int

const (
	monitorActionStop monitorAction = iota
	monitorActionContinue
	monitorActionSleepConstant
	monitorActionSleepExponential
)

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (pm *ProcessManager) monitor() {
	backoff := 1 * time.Second
	var lastBuildErr string

	for {
		pm.mu.Lock()
		isRunning := pm.isRunning
		ctx := pm.ctx
		cfg := pm.config
		isActive := true
		if cfg != nil {
			isActive = cfg.Output.Active
		}
		pm.mu.Unlock()

		if !isRunning || ctx == nil || ctx.Err() != nil {
			return
		}

		if !isActive {
			if cfg != nil && !cfg.Input.ChromiumSource.Active {
				pm.manageOverlays(cfg)
			}
			if !sleepCtx(ctx, 500*time.Millisecond) {
				return
			}
			continue
		}

		runStart := time.Now()
		action, finalModule, isMisconfig := pm.executeSingleRun(&lastBuildErr)
		if time.Since(runStart) > 15*time.Second || action == monitorActionContinue {
			backoff = 1 * time.Second
		}

		if isMisconfig && finalModule != "" {
			log.Printf("Misconfiguration detected for module %s. Disabling the module.", finalModule)
			pm.disableModule(finalModule)
			continue
		}

		if action == monitorActionSleepExponential && finalModule != "" {
			pm.mu.Lock()
			tracker, exists := pm.retries[finalModule]
			if !exists {
				tracker = &RetryTracker{}
				pm.retries[finalModule] = tracker
			}
			if !tracker.LastCrash.IsZero() && time.Since(tracker.LastCrash) > 30*time.Second {
				tracker.ConsecutiveCrashes = 0
			}
			tracker.ConsecutiveCrashes++
			tracker.LastCrash = time.Now()
			crashes := tracker.ConsecutiveCrashes
			pm.mu.Unlock()

			if crashes <= 5 {
				log.Printf("Module %s crashed %d times (executing quick retry in 1s).", finalModule, crashes)
				if !sleepCtx(ctx, 1*time.Second) {
					return
				}
				continue
			} else if crashes <= 7 {
				log.Printf("Module %s crashed %d times (executing delayed retry in 10s).", finalModule, crashes)
				if !sleepCtx(ctx, 10*time.Second) {
					return
				}
				continue
			} else {
				log.Printf("Module %s crashed %d times. Maximum retry threshold exceeded. Disabling module.", finalModule, crashes)
				pm.disableModule(finalModule)
				continue
			}
		}

		switch action {
		case monitorActionStop:
			return
		case monitorActionContinue:
			continue
		case monitorActionSleepConstant:
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		case monitorActionSleepExponential:
			log.Printf("Restarting GStreamer pipeline in %v...", backoff)
			if !sleepCtx(ctx, backoff) {
				return
			}

			backoff *= 2
			maxBackoff := 30 * time.Second
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (pm *ProcessManager) disableModule(module string) {
	if module == "" {
		return
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.config == nil {
		return
	}

	if module == "[chromium]" {
		pm.config.Input.ChromiumSource.Active = false
	} else if module == "[output]" {
		pm.config.Output.Active = false
	}
}

func identifyErrorModule(stderr string, cfg *models.Config) string {
	if cfg == nil || stderr == "" {
		return ""
	}

	for _, dest := range cfg.Output.Destinations {
		if dest == "" {
			continue
		}
		if strings.Contains(stderr, dest) {
			return "[output]"
		}
	}
	return ""
}

func (pm *ProcessManager) executeSingleRun(lastBuildErr *string) (monitorAction, string, bool) {
	pm.mu.Lock()
	ctx := pm.ctx
	cfg := pm.config
	isRunning := pm.isRunning
	pm.mu.Unlock()

	if !isRunning || ctx.Err() != nil {
		return monitorActionStop, "", false
	}

	pm.manageOverlays(cfg)

	args, err := BuildPipelineArgs(cfg)
	if err != nil {
		return monitorActionSleepConstant, "", false
	}

	if len(args) == 0 {
		pm.mu.Lock()
		if pm.isRunning && pm.ctx.Err() == nil {
			pm.cond.Wait()
		}
		pm.mu.Unlock()
		return monitorActionContinue, "", false
	}

	started, runErr, stderrStr := pm.runProcess(ctx, args)
	if !started {
		return monitorActionSleepConstant, "", false
	}

	if ctx.Err() != nil {
		return monitorActionStop, "", false
	}

	pm.mu.Lock()
	wasIntentional := pm.intentionalStop
	pm.intentionalStop = false
	pm.mu.Unlock()
	if wasIntentional {
		log.Println("GStreamer pipeline stopped intentionally (config reload or output toggle).")
		return monitorActionContinue, "", false
	}

	errMsg := "GStreamer pipeline exited unexpectedly."
	var finalModule string
	var isMisconfig bool

	if runErr != nil {
		if stderrStr != "" {
			lowerErr := strings.ToLower(stderrStr)
			if strings.Contains(lowerErr, "no element") ||
				strings.Contains(lowerErr, "syntax error") ||
				strings.Contains(lowerErr, "erroneous pipeline") {
				isMisconfig = true
			}
			finalModule = identifyErrorModule(stderrStr, cfg)
		}
		errMsg = fmt.Sprintf("GStreamer crash detected: %v\n\n--- GSTREAMER ERROR DETAILS ---\n%s\n-------------------------------", runErr, strings.TrimSpace(stderrStr))
	}
	log.Println(errMsg)

	return monitorActionSleepExponential, finalModule, isMisconfig
}

func (pm *ProcessManager) runProcess(ctx context.Context, gstArgs []string) (bool, error, string) {
	gstCmd := exec.Command("gst-launch-1.0", gstArgs...)

	tb := &tailBuffer{}
	gstCmd.Stderr = tb

	gstCmd.Env = append(os.Environ(), "DISPLAY=:99", "PULSE_SERVER=unix:/tmp/pulse-visionbridge/native")

	pm.mu.Lock()
	pm.cmd = gstCmd
	pm.mu.Unlock()

	defer func() {
		pm.mu.Lock()
		pm.cmd = nil
		pm.mu.Unlock()
	}()

	log.Println("Starting GStreamer native X11 pipeline... (Transmitting stream to MediaMTX)")

	err := gstCmd.Start()
	if err != nil {
		return false, err, tb.String()
	}

	errWait, stderrStr := pm.waitForProcess(ctx, gstCmd)
	return true, errWait, stderrStr
}

func (pm *ProcessManager) waitForProcess(ctx context.Context, cmd *exec.Cmd) (error, string) {
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var runErr error
	select {
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		runErr = <-done
	case runErr = <-done:
	}

	stderrStr := ""
	if tb, ok := cmd.Stderr.(*tailBuffer); ok {
		stderrStr = tb.String()
	}

	return runErr, stderrStr
}

// ReloadChromium provides a manual override to force a browser restart in case of critical rendering failures.
func (pm *ProcessManager) ReloadChromium() {
	pm.mu.Lock()
	oldCmd := pm.overlayCmds[99]
	if oldCmd != nil && oldCmd.Process != nil {
		_ = oldCmd.Process.Signal(syscall.SIGTERM)
		delete(pm.overlayCmds, 99)
	}
	cfg := pm.config
	pm.mu.Unlock()

	// Wait briefly for the previous Chromium process to release its profile SingletonLock
	if oldCmd != nil && oldCmd.Process != nil {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if oldCmd.ProcessState != nil {
				break
			}
			if err := oldCmd.Process.Signal(syscall.Signal(0)); err != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if oldCmd.ProcessState == nil && oldCmd.Process.Signal(syscall.Signal(0)) == nil {
			_ = oldCmd.Process.Kill()
			time.Sleep(100 * time.Millisecond)
		}
	}

	if cfg != nil {
		pm.manageOverlays(cfg)
	}
}

// broadcastWSMessage securely transmits JSON payloads to all connected WebSocket clients.
func (pm *ProcessManager) broadcastWSMessage(msg interface{}) {
	pm.wsMutex.Lock()
	defer pm.wsMutex.Unlock()
	
	for client := range pm.wsClients {
		if err := client.WriteJSON(msg); err != nil {
			_ = client.Close()
			delete(pm.wsClients, client)
		}
	}
}
