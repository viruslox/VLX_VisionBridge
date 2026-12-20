package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/user/VLX_VisionBridge/internal/models"
)

// ErrUnknownEgressTarget is returned when an operator/IPC command references an
// egress target name that is not defined under egress.targets in visionbridge.settings.
var ErrUnknownEgressTarget = errors.New("unknown egress target")

// EgressTargetStatus is the safe public view of an egress target exposed over Control API.
// Note: RunOnReady (which contains RTMP stream keys) is intentionally never returned.
type EgressTargetStatus struct {
	Name                string `json:"name"`
	Path                string `json:"path"`
	Enabled             bool   `json:"enabled"`
	AlwaysAvailableFile string `json:"always_available_file,omitempty"`
	Configured          bool   `json:"configured"`
}

type mediaMTXPathPatch struct {
	Source              string `json:"source"`
	AlwaysAvailable     bool   `json:"alwaysAvailable"`
	AlwaysAvailableFile string `json:"alwaysAvailableFile"`
	RunOnReady          string `json:"runOnReady"`
	RunOnReadyRestart   bool   `json:"runOnReadyRestart"`
}

// ApplyEgressTarget pushes the desired Live/Offline state for a single egress
// target directly to the local MediaMTX v3 REST Control API (default 127.0.0.1:9999).
// It issues PATCH /v3/config/paths/patch/<path> and automatically falls back to
// POST /v3/config/paths/add/<path> when the path does not yet exist in MediaMTX.
func ApplyEgressTarget(ctx context.Context, client *http.Client, apiURL string, target models.EgressTarget) error {
	baseURL := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:9999"
	}
	pathName := strings.Trim(strings.TrimSpace(target.Path), "/")
	if pathName == "" {
		return fmt.Errorf("egress target path must not be empty")
	}

	patch := mediaMTXPathPatch{
		Source: "publisher",
	}
	if target.Enabled {
		if strings.TrimSpace(target.AlwaysAvailableFile) != "" {
			patch.AlwaysAvailable = true
			patch.AlwaysAvailableFile = strings.TrimSpace(target.AlwaysAvailableFile)
		}
		patch.RunOnReady = strings.TrimSpace(target.RunOnReady)
		patch.RunOnReadyRestart = target.RunOnReadyRestart
	}

	body, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("marshal mediamtx path patch: %w", err)
	}

	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}

	escaped := url.PathEscape(pathName)
	patchURL := fmt.Sprintf("%s/v3/config/paths/patch/%s", baseURL, escaped)
	status, respBody, err := doMediaMTXRequest(ctx, client, http.MethodPatch, patchURL, body)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		addURL := fmt.Sprintf("%s/v3/config/paths/add/%s", baseURL, escaped)
		status, respBody, err = doMediaMTXRequest(ctx, client, http.MethodPost, addURL, body)
		if err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("mediamtx API returned HTTP %d for path %q: %s", status, pathName, strings.TrimSpace(respBody))
	}
	return nil
}

func doMediaMTXRequest(ctx context.Context, client *http.Client, method, endpoint string, body []byte) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "", fmt.Errorf("create mediamtx request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("mediamtx API request failed (%s %s): %w", method, endpoint, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(raw), nil
}

// ListEgressTargets returns all configured egress targets in deterministic
// alphabetical order without exposing sensitive run_on_ready stream keys.
func (pm *ProcessManager) ListEgressTargets() []EgressTargetStatus {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.config == nil || len(pm.config.Egress.Targets) == 0 {
		return []EgressTargetStatus{}
	}

	names := make([]string, 0, len(pm.config.Egress.Targets))
	for name := range pm.config.Egress.Targets {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]EgressTargetStatus, 0, len(names))
	for _, name := range names {
		t := pm.config.Egress.Targets[name]
		out = append(out, EgressTargetStatus{
			Name:                name,
			Path:                t.Path,
			Enabled:             t.Enabled,
			AlwaysAvailableFile: t.AlwaysAvailableFile,
			Configured:          strings.TrimSpace(t.RunOnReady) != "",
		})
	}
	return out
}

// SetEgressTargetState toggles a named egress target (e.g. "twitch" or "youtube")
// live in MediaMTX via its v3 REST API and persists the enabled flag atomically
// to visionbridge.settings so the Live/Offline state survives reboots.
func (pm *ProcessManager) SetEgressTargetState(targetName string, enabled bool) error {
	name := strings.TrimSpace(targetName)
	if name == "" {
		return ErrUnknownEgressTarget
	}

	pm.mu.Lock()
	if pm.config == nil || pm.config.Egress.Targets == nil {
		pm.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrUnknownEgressTarget, name)
	}
	target, exists := pm.config.Egress.Targets[name]
	if !exists {
		pm.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrUnknownEgressTarget, name)
	}
	apiURL := pm.config.Egress.MediaMTXAPIURL
	pm.mu.Unlock()

	target.Enabled = enabled

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ApplyEgressTarget(ctx, nil, apiURL, target); err != nil {
		return err
	}

	pm.mu.Lock()
	if pm.config != nil && pm.config.Egress.Targets != nil {
		pm.config.Egress.Targets[name] = target
	}
	pm.mu.Unlock()

	if err := pm.writeSettingsScalar([]string{"egress", "targets", name, "enabled"}, strconv.FormatBool(enabled)); err != nil {
		log.Printf("Warning: egress target %q applied live to MediaMTX, but failed to persist enabled=%v to settings: %v", name, enabled, err)
	}

	log.Printf("Egress target %q (path=%s) switched to enabled=%v via MediaMTX REST API.", name, target.Path, enabled)
	return nil
}

// UpdateEgress hot-reloads the egress configuration from disk without restarting
// GStreamer or Chromium, pushing MediaMTX REST API patches only for targets whose
// definition actually changed compared to the in-memory state.
func (pm *ProcessManager) UpdateEgress(newCfg *models.Config) {
	if newCfg == nil {
		return
	}
	pm.mu.Lock()
	var oldTargets map[string]models.EgressTarget
	var oldAPIURL string
	if pm.config != nil {
		oldTargets = pm.config.Egress.Targets
		oldAPIURL = pm.config.Egress.MediaMTXAPIURL
		pm.config.Egress = newCfg.Egress
	}
	apiURL := newCfg.Egress.MediaMTXAPIURL
	apiChanged := oldAPIURL != apiURL
	changed := make(map[string]models.EgressTarget)
	for name, t := range newCfg.Egress.Targets {
		if prev, ok := oldTargets[name]; apiChanged || !ok || prev != t {
			changed[name] = t
		}
	}
	// Any target removed from visionbridge.settings must be patched offline in MediaMTX.
	for name, prev := range oldTargets {
		if _, stillPresent := newCfg.Egress.Targets[name]; !stillPresent && prev.Enabled {
			offline := prev
			offline.Enabled = false
			changed[name] = offline
		}
	}
	parentCtx := pm.ctx
	pm.mu.Unlock()

	if len(changed) == 0 {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	names := make([]string, 0, len(changed))
	for k := range changed {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		t := changed[name]
		if strings.TrimSpace(t.Path) == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		if err := ApplyEgressTarget(ctx, nil, apiURL, t); err != nil {
			log.Printf("Egress hot-reload failed for target %q: %v", name, err)
		} else {
			log.Printf("Egress hot-reload applied target %q (path=%s, enabled=%v).", name, t.Path, t.Enabled)
		}
		cancel()
	}
}

// SyncAllEgress reconciles all configured egress targets against MediaMTX at startup,
// retrying briefly to handle boot ordering when MediaMTX is still initializing.
func (pm *ProcessManager) SyncAllEgress(ctx context.Context) {
	pm.mu.Lock()
	if pm.config == nil || len(pm.config.Egress.Targets) == 0 {
		pm.mu.Unlock()
		return
	}
	apiURL := pm.config.Egress.MediaMTXAPIURL
	targets := make(map[string]models.EgressTarget, len(pm.config.Egress.Targets))
	for k, v := range pm.config.Egress.Targets {
		targets[k] = v
	}
	pm.mu.Unlock()

	names := make([]string, 0, len(targets))
	for k := range targets {
		names = append(names, k)
	}
	sort.Strings(names)

	const maxAttempts = 5
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		allOK := true
		for _, name := range names {
			t := targets[name]
			if strings.TrimSpace(t.Path) == "" {
				continue
			}
			reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := ApplyEgressTarget(reqCtx, nil, apiURL, t)
			cancel()
			if err != nil {
				allOK = false
				log.Printf("Egress startup sync attempt %d/%d failed for target %q: %v", attempt, maxAttempts, name, err)
			} else {
				log.Printf("Egress startup sync applied target %q (path=%s, enabled=%v).", name, t.Path, t.Enabled)
			}
		}
		if allOK {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
