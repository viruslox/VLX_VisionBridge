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
