package controlapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/user/VLX_VisionBridge/internal/config"
	"github.com/user/VLX_VisionBridge/internal/db"
	"github.com/user/VLX_VisionBridge/internal/engine"
	"github.com/user/VLX_VisionBridge/internal/models"
)

func TestControlAPI_StatusGeometryTemplatesAndMedia(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "visionbridge.settings")
	t.Setenv("CONFIG_PATH", configPath)

	mediaDir := filepath.Join(tmpDir, "media")
	require.NoError(t, os.MkdirAll(mediaDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mediaDir, "intro.mp4"), []byte("dummy"), 0644))

	initialYAML := `
output:
  active: true
  resolution: "1920x1080"
  fps: 30
input:
  resolution: "1920x1080"
  framerate: 30
  media_folder_path: "` + mediaDir + `"
  chromium_source:
    active: true
    z0_active: true
    z0_path: "/opt/VLX_VisionBridge/media/intro.mp4"
    z0_x: 100
    z0_y: 200
    z0_width: 640
    z0_height: 360
    z0_volume: 80
`
	require.NoError(t, os.WriteFile(configPath, []byte(initialYAML), 0644))

	// Create a file-only template on disk alongside visionbridge.settings
	fileOnlyTemplate := `
chromium_source:
  active: true
  z0_active: true
  z0_path: "disk_only_path"
`
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "disk_preset.yaml"), []byte(fileOnlyTemplate), 0644))

	dbConn, err := db.InitDB(":memory:")
	require.NoError(t, err)
	defer dbConn.Close()
	require.NoError(t, db.SetupTemplatesTable(dbConn))

	pm := engine.NewProcessManager(dbConn)
	initialCfg, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	pm.UpdateFilter(initialCfg)
	srv := New(pm, dbConn, "127.0.0.1", "0", "admin", "secret", nil)

	// 1. Test /api/media
	reqMedia := httptest.NewRequest(http.MethodGet, "/api/media", nil)
	reqMedia.SetBasicAuth("admin", "secret")
	wMedia := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wMedia, reqMedia)
	require.Equal(t, http.StatusOK, wMedia.Code)
	assert.Contains(t, wMedia.Body.String(), "intro.mp4")

	// 2. Test /api/layer/geometry
	bodyGeom, _ := json.Marshal(map[string]interface{}{
		"index":  0,
		"x":      1280,
		"y":      720,
		"width":  480,
		"height": 270,
	})
	reqGeom := httptest.NewRequest(http.MethodPost, "/api/layer/geometry", bytes.NewReader(bodyGeom))
	reqGeom.SetBasicAuth("admin", "secret")
	wGeom := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wGeom, reqGeom)
	require.Equal(t, http.StatusOK, wGeom.Code)

	updatedBytes, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(updatedBytes), "z0_x: 1280")
	assert.Contains(t, string(updatedBytes), "z0_width: 480")

	// 3. Test /api/templates (lists disk-only template with in_db=false, has_file=true)
	reqList := httptest.NewRequest(http.MethodGet, "/api/templates", nil)
	reqList.SetBasicAuth("admin", "secret")
	wList := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wList, reqList)
	require.Equal(t, http.StatusOK, wList.Code)
	assert.Contains(t, wList.Body.String(), `"name":"disk_preset"`)
	assert.Contains(t, wList.Body.String(), `"in_db":false`)

	// 4. Test /api/templates/import-file (imports disk_preset into SQLite)
	bodyImp, _ := json.Marshal(map[string]string{"name": "disk_preset"})
	reqImp := httptest.NewRequest(http.MethodPost, "/api/templates/import-file", bytes.NewReader(bodyImp))
	reqImp.SetBasicAuth("admin", "secret")
	wImp := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wImp, reqImp)
	require.Equal(t, http.StatusOK, wImp.Code)

	dbYaml, err := db.GetTemplate(dbConn, "disk_preset")
	require.NoError(t, err)
	assert.Contains(t, dbYaml, "disk_only_path")
}

func TestControlAPIEgressLiveOffline(t *testing.T) {
	mtxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mtxSrv.Close()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "visionbridge.settings")
	raw := `egress:
  mediamtx_api_url: "` + mtxSrv.URL + `"
  targets:
    twitch:
      enabled: false
      path: "streamout_twitch"
      always_available_file: "/opt/VLX_FrameFlow/media/fallback.mp4"
      run_on_ready: "ffmpeg -i rtmp://127.0.0.1:1999/streamout_twitch -c copy -f flv rtmp://live.twitch.tv/app/super_secret_key"
      run_on_ready_restart: true
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0600))
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := engine.NewProcessManager(nil)
	pm.UpdateConfig(&models.Config{
		Egress: models.EgressSettings{
			MediaMTXAPIURL: mtxSrv.URL,
			Targets: map[string]models.EgressTarget{
				"twitch": {
					Enabled:             false,
					Path:                "streamout_twitch",
					AlwaysAvailableFile: "/opt/VLX_FrameFlow/media/fallback.mp4",
					RunOnReady:          "ffmpeg -i rtmp://127.0.0.1:1999/streamout_twitch -c copy -f flv rtmp://live.twitch.tv/app/super_secret_key",
					RunOnReadyRestart:   true,
				},
			},
		},
	})
	srv := New(pm, nil, "127.0.0.1", "0", "admin", "secret", nil)

	// GET /api/egress must list twitch without leaking stream key
	reqGet := httptest.NewRequest(http.MethodGet, "/api/egress", nil)
	reqGet.SetBasicAuth("admin", "secret")
	wGet := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wGet, reqGet)
	require.Equal(t, http.StatusOK, wGet.Code)
	assert.Contains(t, wGet.Body.String(), `"name":"twitch"`)
	assert.NotContains(t, wGet.Body.String(), "super_secret_key")

	// POST /api/egress switches twitch live
	body, _ := json.Marshal(map[string]interface{}{"target": "twitch", "enabled": true})
	reqPost := httptest.NewRequest(http.MethodPost, "/api/egress", bytes.NewReader(body))
	reqPost.SetBasicAuth("admin", "secret")
	wPost := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wPost, reqPost)
	require.Equal(t, http.StatusOK, wPost.Code)

	// POST /api/egress with unknown target -> 404
	body404, _ := json.Marshal(map[string]interface{}{"target": "missing", "enabled": true})
	req404 := httptest.NewRequest(http.MethodPost, "/api/egress", bytes.NewReader(body404))
	req404.SetBasicAuth("admin", "secret")
	w404 := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w404, req404)
	require.Equal(t, http.StatusNotFound, w404.Code)
}

func TestLayerPathUpdateWhileInactive(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "visionbridge.settings")
	raw := "input:\n  chromium_source:\n    active: true\n    z3_active: false\n    z3_path: \"\"\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0600))
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := engine.NewProcessManager(nil)
	pm.UpdateConfig(&models.Config{
		Input: models.InputSettings{
			ChromiumSource: models.ChromiumSource{Active: true, Z3Active: false, Z3Path: ""},
		},
	})
	srv := New(pm, nil, "127.0.0.1", "0", "admin", "secret", nil)

	body, _ := json.Marshal(map[string]interface{}{
		"index":   3,
		"enabled": false,
		"path":    "/opt/VLX_VisionBridge/media/webrtc.html?stream=cameraman_01",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/layer", bytes.NewReader(body))
	req.SetBasicAuth("admin", "secret")
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	saved, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Contains(t, string(saved), "z3_active: false")
	assert.Contains(t, string(saved), "webrtc.html?stream=cameraman_01")
}

func TestControlAPI_OutputEncoding(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "visionbridge.settings")
	raw := `output:
  active: true
  resolution: "1920x1080"
  fps: 30
  video_preset: "veryfast"
  video_tune: "zerolatency"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(raw), 0600))
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := engine.NewProcessManager(nil)
	initialCfg, err := config.LoadConfig(cfgPath)
	require.NoError(t, err)
	pm.UpdateConfig(initialCfg)
	srv := New(pm, nil, "127.0.0.1", "0", "admin", "secret", nil)

	// 1. GET /api/status includes normalized video_tune and video_preset
	reqSt := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	reqSt.SetBasicAuth("admin", "secret")
	wSt := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wSt, reqSt)
	require.Equal(t, http.StatusOK, wSt.Code)
	assert.Contains(t, wSt.Body.String(), `"video_tune":"zerolatency"`)
	assert.Contains(t, wSt.Body.String(), `"video_preset":"veryfast"`)

	// 2. POST /api/output/encoding with valid tune + preset persists atomically
	body, _ := json.Marshal(map[string]string{
		"video_tune":   "broadcast",
		"video_preset": "faster",
	})
	reqPost := httptest.NewRequest(http.MethodPost, "/api/output/encoding", bytes.NewReader(body))
	reqPost.SetBasicAuth("admin", "secret")
	wPost := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wPost, reqPost)
	require.Equal(t, http.StatusOK, wPost.Code)
	assert.Contains(t, wPost.Body.String(), `"video_tune":"broadcast"`)
	assert.Contains(t, wPost.Body.String(), `"video_preset":"faster"`)

	// File updated, while in-memory pm.config stays on old values until Watcher triggers UpdateConfig
	reloaded, err := config.LoadConfig(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "broadcast", reloaded.Output.VideoTune)
	assert.Equal(t, "faster", reloaded.Output.VideoPreset)
	assert.Equal(t, "zerolatency", pm.ConfigSnapshot().Output.VideoTune)

	// 3. Invalid video_tune returns 400
	badBody, _ := json.Marshal(map[string]string{"video_tune": "turbo-magic"})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/output/encoding", bytes.NewReader(badBody))
	reqBad.SetBasicAuth("admin", "secret")
	wBad := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wBad, reqBad)
	require.Equal(t, http.StatusBadRequest, wBad.Code)

	// 4. Invalid video_preset returns 400
	badPreset, _ := json.Marshal(map[string]string{"video_preset": "placebo"})
	reqBadP := httptest.NewRequest(http.MethodPost, "/api/output/encoding", bytes.NewReader(badPreset))
	reqBadP.SetBasicAuth("admin", "secret")
	wBadP := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(wBadP, reqBadP)
	require.Equal(t, http.StatusBadRequest, wBadP.Code)
}
