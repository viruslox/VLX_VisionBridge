package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/VLX_VisionBridge/internal/models"
)

func TestProcessManager_Start_AlreadyRunning(t *testing.T) {
	pm := NewProcessManager(nil)
	pm.isRunning = true

	err := pm.Start(context.Background(), &models.Config{Input: models.InputSettings{Resolution: "1920x1080"}})
	if err == nil {
		t.Errorf("Expected error when starting already running process manager")
	} else if err.Error() != "process manager is already running" {
		t.Errorf("Expected 'process manager is already running' error, got: %v", err)
	}
}

func TestProcessManager_Start_Success(t *testing.T) {
	pm := NewProcessManager(nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	config := &models.Config{
		Input: models.InputSettings{Resolution: "1920x1080"},
	}

	err := pm.Start(ctx, config)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	pm.mu.Lock()
	isRunning := pm.isRunning
	pm.mu.Unlock()

	if !isRunning {
		t.Errorf("Expected isRunning to be true")
	}

	// Wait briefly to allow goroutine to start
	time.Sleep(10 * time.Millisecond)

	pm.Stop()
}

func TestProcessManager_Stop_NotRunning(t *testing.T) {
	pm := NewProcessManager(nil)
	// Default state is not running
	pm.Stop()
	if pm.isRunning {
		t.Errorf("Expected isRunning to be false")
	}
}

func TestProcessManager_Stop_RunningNoCmd(t *testing.T) {
	pm := NewProcessManager(nil)
	pm.isRunning = true
	ctx, cancel := context.WithCancel(context.Background())
	pm.cancel = cancel
	pm.ctx = ctx

	pm.Stop()

	if pm.isRunning {
		t.Errorf("Expected isRunning to be false")
	}

	if ctx.Err() == nil {
		t.Errorf("Expected context to be cancelled")
	}
}

func TestProcessManager_Stop_RunningWithCmd(t *testing.T) {
	pm := NewProcessManager(nil)
	pm.isRunning = true
	ctx, cancel := context.WithCancel(context.Background())
	pm.cancel = cancel
	pm.ctx = ctx

	// Start a dummy command
	cmd := exec.Command("sleep", "1") // Reduced from 10 to 1 to speed up test execution
	if err := cmd.Start(); err != nil {
		t.Fatalf("Failed to start dummy command: %v", err)
	}
	pm.cmd = cmd

	pm.Stop()

	if pm.isRunning {
		t.Errorf("Expected isRunning to be false")
	}

	if ctx.Err() == nil {
		t.Errorf("Expected context to be cancelled")
	}

	// Stop() specifically executes a SIGTERM on the running command.
	err := cmd.Wait()
	if err == nil {
		t.Errorf("Expected command to be terminated via SIGTERM, but it exited normally")
	}
}

func TestProcessManager_UpdateConfig(t *testing.T) {
	pm := NewProcessManager(nil)

	// Test update config when no process is running
	config := &models.Config{
		Input: models.InputSettings{Resolution: "1920x1080"},
		Output: models.OutputSettings{
			Resolution: "1920x1080",
		},
	}
	pm.UpdateConfig(config)

	pm.mu.Lock()
	if pm.config != config {
		t.Errorf("Expected config to be updated in memory")
	}
	pm.mu.Unlock()

	// Test condition variable broadcasting functionality
	condUnblocked := make(chan struct{})
	go func() {
		pm.mu.Lock()
		pm.cond.Wait()
		pm.mu.Unlock()
		close(condUnblocked)
	}()

	// Allow waiting goroutine to initialize
	time.Sleep(10 * time.Millisecond)

	newConfig := &models.Config{
		Input: models.InputSettings{Resolution: "1920x1080"},
		Output: models.OutputSettings{
			Resolution: "1280x720",
		},
	}

	// UpdateConfig triggers a config reload and a condition broadcast without terminating processes
	pm.UpdateConfig(newConfig)

	pm.mu.Lock()
	if pm.config != newConfig {
		t.Errorf("Expected config to be successfully updated to newConfig")
	}
	pm.mu.Unlock()

	// Verify condition variable unblocked successfully
	select {
	case <-condUnblocked:
		// Success
	case <-time.After(1 * time.Second):
		t.Errorf("Condition variable was not broadcasted")
	}

	// Note: The assertion expecting a process termination has been removed.
	// As per the new architecture, UpdateConfig relies purely on WebSocket updates 
	// and explicitly preserves process state.
}

func TestMonitor_StopsWhenOutputInactive(t *testing.T) {
	pm := NewProcessManager(nil)
	ctx, cancel := context.WithCancel(context.Background())
	pm.ctx = ctx
	pm.cancel = cancel
	pm.isRunning = true
	pm.config = &models.Config{
		Output: models.OutputSettings{Active: false},
	}

	done := make(chan struct{})
	go func() {
		pm.monitor()
		close(done)
	}()

	time.Sleep(30 * time.Millisecond)
	pm.Stop()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("monitor() leaked and did not exit on Stop() while Output.Active == false")
	}
}

func TestBuildWebRTCHTML_SafeCleanupAndReconnect(t *testing.T) {
	html := buildWebRTCHTML("black; background-image: url(evil)")
	if strings.Contains(html, "background-image") {
		t.Fatalf("expected unsafe CSS bgColor to be sanitized, got:\n%s", html)
	}
	for _, want := range []string{
		"closeActivePC()",
		"scheduleRetry(",
		"oniceconnectionstatechange",
		"map(encodeURIComponent)",
		"catch (err)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("expected webrtc.html to contain %q", want)
		}
	}
}

func TestIsLocalOverlayOriginAndHelpers(t *testing.T) {
	allowed := []string{"", "null", "http://127.0.0.1:50051", "http://localhost:50051", "https://[::1]:8443"}
	for _, o := range allowed {
		if !isLocalOverlayOrigin(o) {
			t.Errorf("expected origin %q to be allowed", o)
		}
	}
	denied := []string{"https://evil.example", "http://192.168.1.50:50051", "http://127.0.0.1.evil.com"}
	for _, o := range denied {
		if isLocalOverlayOrigin(o) {
			t.Errorf("expected origin %q to be denied", o)
		}
	}
	if got := sanitizeCSSColor("#1a2b3c"); got != "#1a2b3c" {
		t.Errorf("sanitizeCSSColor valid hex = %q", got)
	}
	if got := sanitizeCSSColor("rgb(0, 0, 0)"); got != "rgb(0, 0, 0)" {
		t.Errorf("sanitizeCSSColor valid rgb = %q", got)
	}
	if got := sanitizeCSSColor(`red";</style>`); got != "black" {
		t.Errorf("sanitizeCSSColor injection = %q, want black", got)
	}
	if got := jsStringLiteral(`/opt/media/"quoted"\dir`); got != `"/opt/media/\"quoted\"\\dir"` {
		t.Errorf("jsStringLiteral = %s", got)
	}
}

func TestConnector_ValidatesLayerAndVolumeAndStopsCleanly(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "visionbridge.settings")
	initialYAML := "input:\n  chromium_source:\n    z1_active: false\n    z1_volume: 50\n"
	if err := os.WriteFile(cfgPath, []byte(initialYAML), 0600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	t.Setenv("CONFIG_PATH", cfgPath)

	pm := NewProcessManager(nil)

	// Invalid volume string must be rejected without corrupting YAML
	pm.handleControlCommand(ControlCommand{
		Action:  "set_input_state",
		Target:  "volume@layer1",
		Payload: ControlPayload{Text: "not-a-number"},
	})
	raw, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "z1_volume: 50") {
		t.Fatalf("invalid volume corrupted config:\n%s", string(raw))
	}

	// Out-of-range layer index must be rejected
	pm.handleControlCommand(ControlCommand{
		Action:  "set_input_state",
		Target:  "overlay@layer99",
		Payload: ControlPayload{Enabled: true},
	})

	// Valid volume > 100 must be clamped to 100
	pm.handleControlCommand(ControlCommand{
		Action:  "set_input_state",
		Target:  "volume@layer1",
		Payload: ControlPayload{Text: "150"},
	})
	raw, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "z1_volume: 100") {
		t.Fatalf("expected clamped z1_volume: 100, got:\n%s", string(raw))
	}

	// StartConnectorListener must exit promptly when ctx is cancelled
	ctx, cancel := context.WithCancel(context.Background())
	pm.ctx = ctx
	pm.cancel = cancel
	pm.config = &models.Config{
		Connector: models.ConnectorSettings{
			IPCControlIn:  true,
			ControlSocket: filepath.Join(tmpDir, "test_control.sock"),
		},
	}

	done := make(chan struct{})
	go func() {
		pm.StartConnectorListener()
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("StartConnectorListener did not stop cleanly on context cancellation")
	}
}
