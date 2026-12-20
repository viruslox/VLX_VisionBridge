// Package controlapi exposes the always-on control and status HTTP API used by
// the VLX_VisionBridge web GUI. It runs independently of the GStreamer pipeline
// and the IPC connector, and reuses the engine's proven control handler so
// toggles take the same atomic-config-edit / live-apply paths as IPC commands.
package controlapi

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/user/VLX_VisionBridge/internal/engine"
	"github.com/user/VLX_VisionBridge/internal/engine/mixer"
	"github.com/user/VLX_VisionBridge/internal/models"
)

// layerCount is the number of Chromium Z-layers (Z0..Z12).
const layerCount = 13

// Server is the control/status HTTP API.
type Server struct {
	pm       *engine.ProcessManager
	user     string
	pass     string
	shutdown func()
	httpSrv  *http.Server

	db *sql.DB // template store
}

// New builds the control API server. If user is empty, requests are not
// authenticated (the 127.0.0.1 bind is then the only trust boundary).
func New(pm *engine.ProcessManager, dbConn *sql.DB, bindAddr, port, user, pass string, shutdown func()) *Server {
	s := &Server{pm: pm, db: dbConn, user: user, pass: pass, shutdown: shutdown}

	if bindAddr == "" {
		bindAddr = "127.0.0.1"
	}
	if port == "" {
		port = "8770"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/api/status", s.auth(s.handleStatus))
	mux.HandleFunc("/api/output", s.auth(s.handleOutput))
	mux.HandleFunc("/api/output/encoding", s.auth(s.handleOutputEncoding))
	mux.HandleFunc("/api/egress", s.auth(s.handleEgress))
	mux.HandleFunc("/api/chromium/reload", s.auth(s.handleChromiumReload))
	mux.HandleFunc("/api/layer", s.auth(s.handleLayer))
	mux.HandleFunc("/api/layer/geometry", s.auth(s.handleLayerGeometry))
	mux.HandleFunc("/api/volume", s.auth(s.handleVolume))
	mux.HandleFunc("/api/media", s.auth(s.handleMediaList))
	mux.HandleFunc("/api/shutdown", s.auth(s.handleShutdown))

	mux.HandleFunc("/api/templates", s.auth(s.handleTemplatesList))
	mux.HandleFunc("/api/templates/save", s.auth(s.handleTemplateSave))
	mux.HandleFunc("/api/templates/save-file", s.auth(s.handleTemplateSaveFile))
	mux.HandleFunc("/api/templates/import-file", s.auth(s.handleTemplateImportFile))
	mux.HandleFunc("/api/templates/apply", s.auth(s.handleTemplateApply))
	mux.HandleFunc("/api/templates/delete", s.auth(s.handleTemplateDelete))

	s.httpSrv = &http.Server{
		Addr:              net.JoinHostPort(bindAddr, port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

const maxControlBodyBytes = 256 << 10

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst interface{}) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	return json.NewDecoder(r.Body).Decode(dst)
}

// Start runs the HTTP server in the background.
func (s *Server) Start() {
	go func() {
		log.Printf("[ControlAPI] listening on %s", s.httpSrv.Addr)
		if err := s.httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("[ControlAPI] server error: %v", err)
		}
	}()
}

// Stop gracefully shuts the HTTP server down.
func (s *Server) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.httpSrv.Shutdown(ctx)
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.user != "" {
			u, p, ok := r.BasicAuth()
			if !ok ||
				subtle.ConstantTimeCompare([]byte(u), []byte(s.user)) != 1 ||
				subtle.ConstantTimeCompare([]byte(p), []byte(s.pass)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="VLX_VisionBridge"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type layerStatus struct {
	Index  int    `json:"index"`
	Active bool   `json:"active"`
	Path   string `json:"path"`
	Volume int    `json:"volume"`
	X      *int   `json:"x"`
	Y      *int   `json:"y"`
	Width  *int   `json:"width"`
	Height *int   `json:"height"`
}

type statusResponse struct {
	Output struct {
		Active      bool   `json:"active"`
		Resolution  string `json:"resolution"`
		FPS         int    `json:"fps"`
		VideoPreset string `json:"video_preset"`
		VideoTune   string `json:"video_tune"`
	} `json:"output"`
	Chromium struct {
		Active bool `json:"active"`
	} `json:"chromium"`
	OverlayServerActive bool          `json:"overlay_server_active"`
	MediaFolderPath     string        `json:"media_folder_path"`
	Resolution          string                      `json:"resolution"`
	Framerate           int                         `json:"framerate"`
	Layers              []layerStatus               `json:"layers"`
	EgressTargets       []engine.EgressTargetStatus `json:"egress_targets"`
	SystemUsage         SystemUsage                 `json:"system_usage"`
}

// layerState reads a Z-layer's fields by index from the flat ChromiumSource
// struct (Z0..Z12) via reflection, so the 13 layers don't need 13 hand-written
// switch arms. Volume is a *int; nil is reported as 100.
func layerState(c models.ChromiumSource, i int) (active bool, path string, volume int) {
	v := reflect.ValueOf(c)
	if af := v.FieldByName(fmt.Sprintf("Z%dActive", i)); af.IsValid() {
		active = af.Bool()
	}
	if pf := v.FieldByName(fmt.Sprintf("Z%dPath", i)); pf.IsValid() {
		path = pf.String()
	}
	volume = 100
	if vf := v.FieldByName(fmt.Sprintf("Z%dVolume", i)); vf.IsValid() && !vf.IsNil() {
		volume = int(vf.Elem().Int())
	}
	return active, path, volume
}

func layerGeometry(c models.ChromiumSource, i int) (x, y, width, height *int) {
	v := reflect.ValueOf(c)
	readIntPtr := func(field string) *int {
		if f := v.FieldByName(field); f.IsValid() && !f.IsNil() {
			val := int(f.Elem().Int())
			return &val
		}
		return nil
	}
	return readIntPtr(fmt.Sprintf("Z%dX", i)),
		readIntPtr(fmt.Sprintf("Z%dY", i)),
		readIntPtr(fmt.Sprintf("Z%dWidth", i)),
		readIntPtr(fmt.Sprintf("Z%dHeight", i))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.pm.ConfigSnapshot()

	var resp statusResponse
	resp.Output.Active = cfg.Output.Active
	resp.Output.Resolution = cfg.Output.Resolution
	resp.Output.FPS = cfg.Output.FPS
	resp.Output.VideoPreset = mixer.NormalizeVideoPreset(cfg.Output.VideoPreset)
	resp.Output.VideoTune = mixer.NormalizeVideoTune(cfg.Output.VideoTune)
	resp.Chromium.Active = cfg.Input.ChromiumSource.Active
	resp.OverlayServerActive = cfg.Input.OverlayServerActive
	resp.MediaFolderPath = cfg.Input.MediaFolderPath
	if resp.MediaFolderPath == "" {
		resp.MediaFolderPath = "/opt/VLX_VisionBridge/media"
	}
	resp.Resolution = cfg.Input.Resolution
	resp.Framerate = cfg.Input.Framerate
	resp.EgressTargets = s.pm.ListEgressTargets()
	resp.SystemUsage = GetSystemUsage()

	for i := 0; i < layerCount; i++ {
		active, path, volume := layerState(cfg.Input.ChromiumSource, i)
		lx, ly, lw, lh := layerGeometry(cfg.Input.ChromiumSource, i)
		resp.Layers = append(resp.Layers, layerStatus{
			Index:  i,
			Active: active,
			Path:   path,
			Volume: volume,
			X:      lx,
			Y:      ly,
			Width:  lw,
			Height: lh,
		})
	}

	writeJSON(w, http.StatusOK, resp)
}

type outputReq struct {
	Enabled bool `json:"enabled"`
}

func (s *Server) handleOutput(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req outputReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	s.pm.Dispatch(engine.ControlCommand{
		Action:  "set_input_state",
		Target:  "stream",
		Payload: engine.ControlPayload{Enabled: req.Enabled},
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type encodingReq struct {
	VideoTune   string `json:"video_tune"`
	VideoPreset string `json:"video_preset"`
}

func (s *Server) handleOutputEncoding(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req encodingReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	rawTune := strings.TrimSpace(req.VideoTune)
	rawPreset := strings.TrimSpace(req.VideoPreset)
	if rawTune == "" && rawPreset == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "video_tune or video_preset is required"})
		return
	}

	var tune, preset string
	if rawTune != "" {
		v, ok := mixer.ValidVideoTune(rawTune)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid video_tune (allowed: zerolatency, broadcast, broadcast-bframes)"})
			return
		}
		tune = v
	}
	if rawPreset != "" {
		v, ok := mixer.ValidVideoPreset(rawPreset)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid video_preset (allowed: ultrafast, superfast, veryfast, faster, fast, medium)"})
			return
		}
		preset = v
	}

	if err := s.pm.SetOutputEncoding(tune, preset); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	cfg := s.pm.ConfigSnapshot()
	if tune == "" {
		tune = mixer.NormalizeVideoTune(cfg.Output.VideoTune)
	}
	if preset == "" {
		preset = mixer.NormalizeVideoPreset(cfg.Output.VideoPreset)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":           true,
		"video_tune":   tune,
		"video_preset": preset,
	})
}

type egressReq struct {
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
}

func (s *Server) handleEgress(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.pm.ConfigSnapshot()
		apiURL := cfg.Egress.MediaMTXAPIURL
		if apiURL == "" {
			apiURL = "http://127.0.0.1:9999"
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"mediamtx_api_url": apiURL,
			"targets":          s.pm.ListEgressTargets(),
		})
	case http.MethodPost:
		var req egressReq
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		if strings.TrimSpace(req.Target) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target is required"})
			return
		}
		if err := s.pm.SetEgressTargetState(req.Target, req.Enabled); err != nil {
			if errors.Is(err, engine.ErrUnknownEgressTarget) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":      true,
			"target":  req.Target,
			"enabled": req.Enabled,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET or POST required"})
	}
}

type layerReq struct {
	Index   int     `json:"index"`
	Enabled bool    `json:"enabled"`
	Path    *string `json:"path"` // optional; when enabling and omitted, current path is preserved
}

func (s *Server) handleLayer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req layerReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Index < 0 || req.Index >= layerCount {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "layer index out of range (0-12)"})
		return
	}

	// Preserve the existing path on pure active toggles (when Path is nil),
	// while still honoring an explicit Path update even when the layer is currently OFF.
	text := ""
	if req.Path != nil {
		text = *req.Path
	} else if req.Enabled {
		cfg := s.pm.ConfigSnapshot()
		_, cur, _ := layerState(cfg.Input.ChromiumSource, req.Index)
		text = cur
	}

	s.pm.Dispatch(engine.ControlCommand{
		Action:  "set_input_state",
		Target:  fmt.Sprintf("overlay@layer%d", req.Index),
		Payload: engine.ControlPayload{Enabled: req.Enabled, Text: text, SetPath: req.Path != nil},
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type volumeReq struct {
	Index  int `json:"index"`
	Volume int `json:"volume"`
}

func (s *Server) handleVolume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req volumeReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Index < 0 || req.Index >= layerCount {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "layer index out of range (0-12)"})
		return
	}
	s.pm.Dispatch(engine.ControlCommand{
		Action:  "set_input_state",
		Target:  fmt.Sprintf("volume@layer%d", req.Index),
		Payload: engine.ControlPayload{Text: strconv.Itoa(req.Volume)},
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChromiumReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	s.pm.Dispatch(engine.ControlCommand{
		Action: "reload",
		Target: "chromium",
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type geometryReq struct {
	Index  int  `json:"index"`
	X      *int `json:"x"`
	Y      *int `json:"y"`
	Width  *int `json:"width"`
	Height *int `json:"height"`
}

func (s *Server) handleLayerGeometry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req geometryReq
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Index < 0 || req.Index >= layerCount {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "layer index out of range (0-12)"})
		return
	}
	if err := s.pm.SetLayerGeometry(req.Index, req.X, req.Y, req.Width, req.Height); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMediaList(w http.ResponseWriter, r *http.Request) {
	cfg := s.pm.ConfigSnapshot()
	mediaDir := cfg.Input.MediaFolderPath
	if mediaDir == "" {
		mediaDir = "/opt/VLX_VisionBridge/media"
	}
	items := make([]string, 0)
	if entries, err := os.ReadDir(mediaDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if e.IsDir() {
				items = append(items, filepath.Join(mediaDir, name))
			} else {
				lower := strings.ToLower(name)
				if strings.HasSuffix(lower, ".mp4") || strings.HasSuffix(lower, ".webm") ||
					strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".jpg") ||
					strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".html") {
					items = append(items, filepath.Join(mediaDir, name))
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"media_folder_path": mediaDir,
		"items":             items,
	})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	go func() {
		time.Sleep(150 * time.Millisecond)
		if s.shutdown != nil {
			s.shutdown()
		}
	}()
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
