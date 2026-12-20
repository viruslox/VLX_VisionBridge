package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectInstallMode_VisionBridge(t *testing.T) {
	baseDir := t.TempDir()
	systemdDir := t.TempDir()

	if isUpdate, u := DetectInstallMode(baseDir, systemdDir); isUpdate || u != "" {
		t.Fatalf("expected fresh install, got isUpdate=%v user=%q", isUpdate, u)
	}

	unit := "[Service]\nUser=vbuser\nExecStart=/opt/VLX_VisionBridge/bin/VLX_VisionBridge\n"
	_ = os.WriteFile(filepath.Join(systemdDir, "visionbridge.service"), []byte(unit), 0644)

	isUpdate, u := DetectInstallMode(baseDir, systemdDir)
	if !isUpdate || u != "vbuser" {
		t.Fatalf("expected update with user 'vbuser', got isUpdate=%v user=%q", isUpdate, u)
	}
}

func TestRunDoctor_VisionBridge_DetectsLingeringPermsAndDrift(t *testing.T) {
	srcDir := t.TempDir()
	baseDir := t.TempDir()
	systemdDir := t.TempDir()
	lingerDir := t.TempDir()
	sockDir := t.TempDir()

	_ = os.Chmod(sockDir, 0777)
	_ = os.WriteFile(filepath.Join(lingerDir, "someuser"), []byte(""), 0644)

	etcDir := filepath.Join(baseDir, "etc")
	varDir := filepath.Join(baseDir, "var")
	_ = os.MkdirAll(etcDir, 0755)
	_ = os.MkdirAll(varDir, 0755)
	_ = os.Chmod(etcDir, 0755)

	_ = os.WriteFile(filepath.Join(etcDir, "visionbridge.settings"), []byte("control_api:\n  bind_address: 0.0.0.0\n"), 0644)
	_ = os.WriteFile(filepath.Join(etcDir, "frontend.settings"), []byte("bind_address=0.0.0.0\n"), 0644)
	_ = os.WriteFile(filepath.Join(systemdDir, "visionbridge.service"), []byte("[Service]\nUser=visionbridge\n"), 0644)

	findings := RunDoctor(DeployOptions{
		SourceDir:  srcDir,
		BaseDir:    baseDir,
		SystemdDir: systemdDir,
		SocketDir:  sockDir,
		LingerDir:  lingerDir,
	}, "visionbridge", true)

	var lines []string
	for _, f := range findings {
		lines = append(lines, string(f.Severity)+":"+f.Message)
	}
	joined := strings.Join(lines, "\n")

	for _, want := range []string{
		"Backend binary not found",
		"Systemd lingering enabled for user(s): someuser",
		"world-accessible",
		"expected 0600",
		"control_api.bind_address is 0.0.0.0",
		"frontend.settings binds to 0.0.0.0",
		"differs from hardened template",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected doctor findings to contain %q, got:\n%s", want, joined)
		}
	}
}
