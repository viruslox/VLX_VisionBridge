package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/user/VLX_VisionBridge/internal/models"
)

func TestApplyEgressTarget_LiveOfflineAndFallbackAdd(t *testing.T) {
	var mu sync.Mutex
	var calls []struct {
		Method string
		Path   string
		Body   mediaMTXPathPatch
	}
	pathExists := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body mediaMTXPathPatch
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls = append(calls, struct {
			Method string
			Path   string
			Body   mediaMTXPathPatch
		}{Method: r.Method, Path: r.URL.Path, Body: body})
		exists := pathExists
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v3/config/paths/add/") {
			pathExists = true
		}
		mu.Unlock()

		if r.Method == http.MethodPatch && !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	target := models.EgressTarget{
		Enabled:             true,
		Path:                "streamout_twitch",
		AlwaysAvailableFile: "/opt/VLX_FrameFlow/media/fallback_48k_1080p.mp4",
		RunOnReady:          "ffmpeg -i rtmp://127.0.0.1:1999/streamout_twitch -c copy -f flv rtmp://live.twitch.tv/app/secret",
		RunOnReadyRestart:   true,
	}

	// 1. First call: PATCH returns 404 -> falls back to POST /add/streamout_twitch with live params
	if err := ApplyEgressTarget(context.Background(), nil, srv.URL, target); err != nil {
		t.Fatalf("ApplyEgressTarget(live) failed: %v", err)
	}
	if len(calls) != 2 || calls[0].Method != http.MethodPatch || calls[1].Method != http.MethodPost {
		t.Fatalf("expected PATCH->404->POST fallback, got %+v", calls)
	}
	if !calls[1].Body.AlwaysAvailable || calls[1].Body.RunOnReady != target.RunOnReady || !calls[1].Body.RunOnReadyRestart {
		t.Errorf("unexpected live payload sent to MediaMTX: %+v", calls[1].Body)
	}

	// 2. Second call (offline): PATCH succeeds directly and clears alwaysAvailable + runOnReady
	target.Enabled = false
	if err := ApplyEgressTarget(context.Background(), nil, srv.URL, target); err != nil {
		t.Fatalf("ApplyEgressTarget(offline) failed: %v", err)
	}
	if len(calls) != 3 || calls[2].Method != http.MethodPatch {
		t.Fatalf("expected direct PATCH on existing path, got %+v", calls)
	}
	if calls[2].Body.AlwaysAvailable || calls[2].Body.RunOnReady != "" || calls[2].Body.RunOnReadyRestart {
		t.Errorf("expected offline payload to clear alwaysAvailable and runOnReady, got %+v", calls[2].Body)
	}
}

func TestSetEgressTargetStatePersists0600AndIPCDispatch(t *testing.T) {
	var lastPatch mediaMTXPathPatch
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&lastPatch)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "visionbridge.settings")
	raw := `egress:
  mediamtx_api_url: "` + srv.URL + `"
  targets:
    twitch:
      enabled: false
      path: "streamout_twitch"
      always_available_file: "/opt/VLX_FrameFlow/media/fallback.mp4"
      run_on_ready: "ffmpeg -i rtmp://127.0.0.1:1999/streamout_twitch -c copy -f flv rtmp://example/app/secret_key"
      run_on_ready_restart: true
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := NewProcessManager(nil)
	pm.config = &models.Config{
		Egress: models.EgressSettings{
			MediaMTXAPIURL: srv.URL,
			Targets: map[string]models.EgressTarget{
				"twitch": {
					Enabled:             false,
					Path:                "streamout_twitch",
					AlwaysAvailableFile: "/opt/VLX_FrameFlow/media/fallback.mp4",
					RunOnReady:          "ffmpeg -i rtmp://127.0.0.1:1999/streamout_twitch -c copy -f flv rtmp://example/app/secret_key",
					RunOnReadyRestart:   true,
				},
			},
		},
	}

	// Unknown target returns ErrUnknownEgressTarget
	if err := pm.SetEgressTargetState("nonexistent", true); !errors.Is(err, ErrUnknownEgressTarget) {
		t.Fatalf("expected ErrUnknownEgressTarget, got %v", err)
	}

	// Dispatch via IPC set_egress_state switches twitch live and persists enabled: true with 0600 permissions
	pm.Dispatch(ControlCommand{
		Action:  "set_egress_state",
		Target:  "twitch",
		Payload: ControlPayload{Enabled: true},
	})

	if !lastPatch.AlwaysAvailable || !strings.Contains(lastPatch.RunOnReady, "secret_key") {
		t.Fatalf("expected live MediaMTX patch after IPC set_egress_state, got %+v", lastPatch)
	}

	// Verify file permissions stayed 0600 and enabled persisted
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("expected visionbridge.settings permissions preserved at 0600, got %o", info.Mode().Perm())
	}
	saved, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(saved), "enabled: true") {
		t.Errorf("expected enabled: true persisted to visionbridge.settings, got:\n%s", string(saved))
	}

	// Verify ListEgressTargets never exposes stream keys
	list := pm.ListEgressTargets()
	if len(list) != 1 || list[0].Name != "twitch" || !list[0].Enabled || !list[0].Configured {
		t.Fatalf("unexpected ListEgressTargets: %+v", list)
	}
	marshaled, _ := json.Marshal(list)
	if strings.Contains(string(marshaled), "secret_key") {
		t.Fatalf("SECURITY: stream key leaked in ListEgressTargets JSON: %s", string(marshaled))
	}
}

func TestWriteSettingsScalarInsertsMissingEnabledAndHotReload(t *testing.T) {
	var patchCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		patchCount++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "visionbridge.settings")
	// Note: 'enabled' key intentionally omitted on target
	initialYAML := "egress:\n  mediamtx_api_url: \"" + srv.URL + "\"\n  targets:\n    youtube:\n      path: \"streamout_youtube\"\n      run_on_ready: \"ffmpeg -i rtmp://127.0.0.1:1999/streamout_youtube\"\n"
	if err := os.WriteFile(cfgPath, []byte(initialYAML), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := NewProcessManager(nil)
	pm.config = &models.Config{
		Egress: models.EgressSettings{
			MediaMTXAPIURL: srv.URL,
			Targets: map[string]models.EgressTarget{
				"youtube": {
					Path:       "streamout_youtube",
					RunOnReady: "ffmpeg -i rtmp://127.0.0.1:1999/streamout_youtube",
				},
			},
		},
	}

	if err := pm.SetEgressTargetState("youtube", true); err != nil {
		t.Fatalf("SetEgressTargetState failed: %v", err)
	}
	saved, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(saved), "enabled: true") {
		t.Fatalf("expected missing 'enabled' key to be inserted into YAML, got:\n%s", string(saved))
	}

	// Self-echo hot-reload with identical state must not send redundant MediaMTX PATCH
	before := patchCount
	pm.UpdateEgress(&models.Config{Egress: pm.config.Egress})
	if patchCount != before {
		t.Errorf("expected no redundant PATCH on unchanged UpdateEgress, got %d extra", patchCount-before)
	}

	// External edit changing target must trigger PATCH via UpdateEgress
	updated := &models.Config{
		Egress: models.EgressSettings{
			MediaMTXAPIURL: srv.URL,
			Targets: map[string]models.EgressTarget{
				"youtube": {
					Enabled:    false,
					Path:       "streamout_youtube",
					RunOnReady: "ffmpeg -i rtmp://127.0.0.1:1999/streamout_youtube",
				},
			},
		},
	}
	pm.UpdateEgress(updated)
	if patchCount != before+1 {
		t.Errorf("expected 1 PATCH on modified UpdateEgress, got %d", patchCount-before)
	}
}
