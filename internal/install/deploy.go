package install

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/user/VLX_VisionBridge/internal/config"
	"github.com/user/VLX_VisionBridge/internal/db"
)

// Severity classifies a deploy doctor diagnostic finding.
type Severity string

const (
	SeverityOK    Severity = "OK"
	SeverityWarn  Severity = "WARN"
	SeverityError Severity = "ERROR"
)

// Finding describes a single check result produced by the deploy doctor.
type Finding struct {
	Severity Severity
	Area     string
	Message  string
	Hint     string
}

// DeployOptions controls the standalone ./deploy binary for VLX_VisionBridge.
type DeployOptions struct {
	CheckOnly  bool
	AutoYes    bool
	NoStart    bool
	SourceDir  string
	BaseDir    string
	SystemdDir string
	SocketDir  string
	LingerDir  string
}

// DefaultDeployOptions returns production defaults rooted at the executable directory.
func DefaultDeployOptions() DeployOptions {
	srcDir := "."
	if exe, err := os.Executable(); err == nil {
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil {
			exe = resolved
		}
		srcDir = filepath.Dir(exe)
	}
	return DeployOptions{
		SourceDir:  srcDir,
		BaseDir:    "/opt/VLX_VisionBridge",
		SystemdDir: "/etc/systemd/system",
		SocketDir:  "/opt/sockets",
		LingerDir:  "/var/lib/systemd/linger",
	}
}

// DetectInstallMode reports whether VLX_VisionBridge is already installed and extracts
// the configured service User= from visionbridge.service if present.
func DetectInstallMode(baseDir, systemdDir string) (isUpdate bool, existingUser string) {
	unitPath := filepath.Join(systemdDir, "visionbridge.service")
	if raw, err := os.ReadFile(unitPath); err == nil {
		isUpdate = true
		existingUser = parseSystemdUnitField(string(raw), "User")
	}
	if _, err := os.Stat(filepath.Join(baseDir, "bin", "VLX_VisionBridge")); err == nil {
		isUpdate = true
	}
	if _, err := os.Stat(filepath.Join(baseDir, "etc", "visionbridge.settings")); err == nil {
		isUpdate = true
	}
	return isUpdate, existingUser
}

func parseSystemdUnitField(content, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}

// RunDoctor inspects binaries, GStreamer/Xvfb/PulseAudio/Chromium prerequisites,
// audio lingering, permissions, YAML validity, legacy CGI leftovers, and systemd unit drift.
func RunDoctor(opts DeployOptions, serviceUser string, isUpdate bool) []Finding {
	var findings []Finding

	// 1. Built binaries
	backendBin := filepath.Join(opts.SourceDir, "VLX_VisionBridge")
	if info, err := os.Stat(backendBin); err != nil || info.IsDir() {
		sev := SeverityError
		if opts.CheckOnly && isUpdate {
			sev = SeverityWarn
		}
		findings = append(findings, Finding{
			Severity: sev,
			Area:     "build",
			Message:  fmt.Sprintf("Backend binary not found at %s", backendBin),
			Hint:     "Run ./build.sh as a non-root user before running ./deploy as root",
		})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "build", Message: "Backend binary VLX_VisionBridge ready"})
	}

	frontendBin := filepath.Join(opts.SourceDir, "VLX_VisionBridge_frontend")
	if info, err := os.Stat(frontendBin); err != nil || info.IsDir() {
		findings = append(findings, Finding{
			Severity: SeverityWarn,
			Area:     "build",
			Message:  fmt.Sprintf("Frontend binary not found at %s (frontend will be skipped)", frontendBin),
			Hint:     "Run ./build.sh to compile VLX_VisionBridge_frontend",
		})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "build", Message: "Frontend binary VLX_VisionBridge_frontend ready"})
	}

	// 2. Runtime prerequisites
	if _, err := exec.LookPath("systemctl"); err != nil {
		findings = append(findings, Finding{Severity: SeverityError, Area: "env", Message: "systemctl not found in PATH"})
	} else {
		findings = append(findings, Finding{Severity: SeverityOK, Area: "env", Message: "systemd available"})
	}

	for _, tool := range []struct {
		bin string
		sev Severity
		msg string
	}{
		{"gst-launch-1.0", SeverityWarn, "gst-launch-1.0 not found (required for GStreamer pipeline)"},
		{"Xvfb", SeverityWarn, "Xvfb not found (required for Chromium display :99)"},
		{"pulseaudio", SeverityWarn, "pulseaudio not found (required for isolated audio loopback)"},
	} {
		if _, err := exec.LookPath(tool.bin); err != nil {
			findings = append(findings, Finding{Severity: tool.sev, Area: "deps", Message: tool.msg})
		} else {
			findings = append(findings, Finding{Severity: SeverityOK, Area: "deps", Message: tool.bin + " available"})
		}
	}

	if _, err := exec.LookPath("chromium"); err != nil {
		if _, err2 := exec.LookPath("chromium-browser"); err2 != nil {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "deps",
				Message:  "chromium / chromium-browser not found in PATH",
				Hint:     "Install chromium package if HTML/WebRTC overlays are enabled",
			})
		}
	}

	// 3. Check systemd user lingering (CRITICAL audio constraint)
	if opts.LingerDir != "" {
		if entries, err := os.ReadDir(opts.LingerDir); err == nil && len(entries) > 0 {
			var lingered []string
			for _, e := range entries {
				if !e.IsDir() {
					lingered = append(lingered, e.Name())
				}
			}
			if len(lingered) > 0 {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "audio",
					Message:  fmt.Sprintf("Systemd lingering enabled for user(s): %s (conflicts with VisionBridge PulseAudio loopback)", strings.Join(lingered, ", ")),
					Hint:     "Will run loginctl disable-linger during deploy",
				})
			}
		}
	}

	if !isUpdate {
		return findings
	}

	// 4. Directory & socket permissions
	for _, sub := range []string{"etc", "var"} {
		dirPath := filepath.Join(opts.BaseDir, sub)
		if info, err := os.Stat(dirPath); err == nil {
			if info.Mode().Perm()&0007 != 0 {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "perms",
					Message:  fmt.Sprintf("%s has world-accessible permissions %04o (expected 0750)", dirPath, info.Mode().Perm()),
					Hint:     "Will be tightened to 0750 during deploy",
				})
			}
		}
	}
	if opts.SocketDir != "" {
		if info, err := os.Stat(opts.SocketDir); err != nil {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "ipc",
				Message:  fmt.Sprintf("%s does not exist (will be created 0770)", opts.SocketDir),
			})
		} else if info.Mode().Perm()&0007 != 0 {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "ipc",
				Message:  fmt.Sprintf("%s is world-accessible (%04o; expected 0770)", opts.SocketDir, info.Mode().Perm()),
				Hint:     "Will be tightened to 0770 during deploy",
			})
		}
	}

	// 5. Settings YAML validation, permissions & bind checks
	settingsPath := filepath.Join(opts.BaseDir, "etc", "visionbridge.settings")
	if info, err := os.Stat(settingsPath); err == nil {
		if info.Mode().Perm()&0077 != 0 {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "perms",
				Message:  fmt.Sprintf("%s has mode %04o (expected 0600)", settingsPath, info.Mode().Perm()),
				Hint:     "Will be tightened to 0600 during deploy",
			})
		}
		cfg, cfgErr := config.LoadConfig(settingsPath)
		if cfgErr != nil {
			findings = append(findings, Finding{
				Severity: SeverityError,
				Area:     "config",
				Message:  fmt.Sprintf("Invalid visionbridge.settings: %v", cfgErr),
				Hint:     "Fix YAML syntax in " + settingsPath,
			})
		} else {
			findings = append(findings, Finding{Severity: SeverityOK, Area: "config", Message: "visionbridge.settings parses cleanly"})
			if cfg.ControlAPI.BindAddr == "0.0.0.0" || cfg.ControlAPI.BindAddr == "::" {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "security",
					Message:  fmt.Sprintf("control_api.bind_address is %s (recommended: 127.0.0.1)", cfg.ControlAPI.BindAddr),
				})
			}
		}
	}

	frontendSettings := filepath.Join(opts.BaseDir, "etc", "frontend.settings")
	if info, err := os.Stat(frontendSettings); err == nil {
		if info.Mode().Perm()&0077 != 0 {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "perms",
				Message:  fmt.Sprintf("%s has mode %04o (expected 0600)", frontendSettings, info.Mode().Perm()),
			})
		}
		if raw, rErr := os.ReadFile(frontendSettings); rErr == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				t := strings.TrimSpace(line)
				if idx := strings.IndexByte(t, '='); idx > 0 && !strings.HasPrefix(t, "#") {
					k := strings.TrimSpace(t[:idx])
					v := strings.Trim(strings.TrimSpace(t[idx+1:]), "\"'")
					if k == "bind_address" && (v == "0.0.0.0" || v == "::") {
						findings = append(findings, Finding{
							Severity: SeverityWarn,
							Area:     "security",
							Message:  "frontend.settings binds to 0.0.0.0/:: (recommended: 127.0.0.1)",
						})
					}
				}
			}
		}
	}

	// 6. Legacy Apache CGI switch warning
	for _, legacyCGI := range []string{"/usr/lib/cgi-bin/mediamtx-live", "/usr/lib/cgi-bin/mediamtx-offline", "/usr/lib/cgi-bin/visionbridge-control"} {
		if _, err := os.Stat(legacyCGI); err == nil {
			findings = append(findings, Finding{
				Severity: SeverityWarn,
				Area:     "security",
				Message:  fmt.Sprintf("Legacy CGI script still present: %s", legacyCGI),
				Hint:     "Migrate to native VisionBridge egress control (/api/egress or IPC set_egress_state) and remove CGI + www-data sudoers",
			})
		}
	}

	// 7. Group membership check
	if serviceUser != "" {
		if fg, err := user.LookupGroup("frameflow"); err == nil && fg != nil {
			if !userInGroup(serviceUser, "frameflow") {
				findings = append(findings, Finding{
					Severity: SeverityWarn,
					Area:     "groups",
					Message:  fmt.Sprintf("User '%s' is not in 'frameflow' group (needed for /opt/sockets IPC)", serviceUser),
					Hint:     "Will run usermod -a -G frameflow " + serviceUser + " during deploy",
				})
			}
		}
	}

	// 8. Systemd unit drift check
	effectiveUser := serviceUser
	if effectiveUser == "" {
		effectiveUser = "visionbridge"
	}
	checkUnitDrift(&findings, filepath.Join(opts.SystemdDir, "visionbridge.service"),
		GenerateBackendSystemdUnit(effectiveUser, opts.BaseDir))
	if _, err := os.Stat(filepath.Join(opts.SystemdDir, "visionbridge-frontend.service")); err == nil {
		checkUnitDrift(&findings, filepath.Join(opts.SystemdDir, "visionbridge-frontend.service"),
			GenerateFrontendSystemdUnit(effectiveUser, opts.BaseDir, frontendSettings))
	}
	if _, err := os.Stat(filepath.Join(opts.SystemdDir, "visionbridge-mediamtx.service")); err == nil {
		egressUser, egressCfg := resolveMediaMTXEgressUnitParams(effectiveUser, opts.BaseDir)
		checkUnitDrift(&findings, filepath.Join(opts.SystemdDir, "visionbridge-mediamtx.service"),
			GenerateMediaMTXEgressSystemdUnit(egressUser, "/opt/mediamtx", egressCfg))
	}

	return findings
}

func checkUnitDrift(findings *[]Finding, unitPath, expected string) {
	raw, err := os.ReadFile(unitPath)
	name := filepath.Base(unitPath)
	if err != nil {
		*findings = append(*findings, Finding{
			Severity: SeverityWarn,
			Area:     "systemd",
			Message:  fmt.Sprintf("%s missing (will be created)", name),
		})
		return
	}
	if string(raw) != expected {
		*findings = append(*findings, Finding{
			Severity: SeverityWarn,
			Area:     "systemd",
			Message:  fmt.Sprintf("%s differs from hardened template (will be updated)", name),
		})
	} else {
		*findings = append(*findings, Finding{Severity: SeverityOK, Area: "systemd", Message: fmt.Sprintf("%s up to date", name)})
	}
}

func userInGroup(username, groupName string) bool {
	out, err := exec.Command("id", "-nG", username).Output()
	if err != nil {
		return false
	}
	for _, g := range strings.Fields(string(out)) {
		if g == groupName {
			return true
		}
	}
	return false
}

func printFindings(findings []Finding) (errorsCount, warnsCount int) {
	fmt.Println("\n--- Environment & Inconsistency Check (Doctor) ---")
	for _, f := range findings {
		switch f.Severity {
		case SeverityError:
			errorsCount++
		case SeverityWarn:
			warnsCount++
		}
		fmt.Printf("  [%-5s] [%-8s] %s\n", f.Severity, f.Area, f.Message)
		if f.Hint != "" && f.Severity != SeverityOK {
			fmt.Printf("                     -> %s\n", f.Hint)
		}
	}
	fmt.Printf("Summary: %d error(s), %d warning(s)\n", errorsCount, warnsCount)
	return errorsCount, warnsCount
}

func askConfirm(prompt string, autoYes bool) bool {
	if autoYes {
		fmt.Printf("%s [auto-yes]\n", prompt)
		return true
	}
	reader := bufio.NewReader(os.Stdin)
	fmt.Printf("%s [y/N]: ", prompt)
	line, err := reader.ReadString('\n')
	if err != nil {
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes" || ans == "s" || ans == "si"
}

func isServiceActive(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

func stopServices(units []string) []string {
	var stopped []string
	for _, u := range units {
		if isServiceActive(u) {
			fmt.Printf("Stopping %s...\n", u)
			if err := exec.Command("systemctl", "stop", u).Run(); err != nil {
				fmt.Printf("  Warning: failed to stop %s: %v\n", u, err)
			} else {
				stopped = append(stopped, u)
			}
		}
	}
	return stopped
}

func startAndVerifyServices(units []string, healthURL string) error {
	var failed []string
	for _, u := range units {
		fmt.Printf("Starting %s...\n", u)
		if err := exec.Command("systemctl", "start", u).Run(); err != nil {
			fmt.Printf("  [ERROR] Failed to start %s: %v\n", u, err)
			failed = append(failed, u)
		}
	}
	if len(units) > 0 {
		time.Sleep(2 * time.Second)
	}
	for _, u := range units {
		if !isServiceActive(u) {
			fmt.Printf("  [ERROR] %s is NOT active after start! Last journal lines:\n", u)
			out, _ := exec.Command("journalctl", "-u", u, "-n", "20", "--no-pager").CombinedOutput()
			fmt.Println(string(out))
			failed = append(failed, u)
		} else {
			fmt.Printf("  [OK] %s is active.\n", u)
		}
	}
	if healthURL != "" && len(failed) == 0 {
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Get(healthURL)
		if err != nil {
			fmt.Printf("  [WARN] Health probe %s failed: %v\n", healthURL, err)
		} else {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				fmt.Printf("  [OK] Health probe %s -> 200 OK\n", healthURL)
			} else {
				fmt.Printf("  [WARN] Health probe %s returned HTTP %d\n", healthURL, resp.StatusCode)
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("one or more services failed to start cleanly")
	}
	return nil
}

// RunDeploy executes the unified 5-stage deploy workflow for VLX_VisionBridge.
func RunDeploy(opts DeployOptions) error {
	fmt.Println("====================================================")
	fmt.Println("  VLX_VisionBridge — Unified Deploy & Doctor")
	fmt.Println("====================================================")

	if os.Geteuid() != 0 {
		return fmt.Errorf("deploy must be run as root (switch to root with 'su -' and run /path/to/VLX_VisionBridge/deploy)")
	}

	isUpdate, existingUser := DetectInstallMode(opts.BaseDir, opts.SystemdDir)
	modeLabel := "INSTALL"
	if isUpdate {
		modeLabel = "UPDATE"
	}
	fmt.Printf("Detected mode: %s (target: %s)\n", modeLabel, opts.BaseDir)
	if existingUser != "" {
		fmt.Printf("Detected service user: %s\n", existingUser)
	}

	preFindings := RunDoctor(opts, existingUser, isUpdate)
	errCount, _ := printFindings(preFindings)

	if opts.CheckOnly {
		if errCount > 0 {
			return fmt.Errorf("doctor found %d error(s)", errCount)
		}
		return nil
	}
	if errCount > 0 {
		return fmt.Errorf("cannot proceed: resolve the %d [ERROR] item(s) above first", errCount)
	}

	stopOrder := []string{"visionbridge-frontend.service", "visionbridge.service", "visionbridge-mediamtx.service"}
	activeBefore := []string{}
	for _, u := range stopOrder {
		if isServiceActive(u) {
			activeBefore = append(activeBefore, u)
		}
	}

	fmt.Println("\n--- Deployment Plan ---")
	fmt.Printf("  Action:          %s into %s\n", modeLabel, opts.BaseDir)
	if len(activeBefore) > 0 {
		fmt.Printf("  Stop before:     %s\n", strings.Join(activeBefore, ", "))
	}
	fmt.Println("  Update/Install:  binaries, merged *.settings (0600), audio disable-linger, hardened systemd units")
	if !opts.NoStart {
		fmt.Println("  After deploy:    reload systemd, start services & verify health")
	}

	if !askConfirm(fmt.Sprintf("\nProceed with VLX_VisionBridge %s?", modeLabel), opts.AutoYes) {
		fmt.Println("Aborted by user.")
		return nil
	}

	wasActive := map[string]bool{}
	if isUpdate {
		fmt.Println("\n--- Stopping Active Services ---")
		for _, u := range stopServices(stopOrder) {
			wasActive[u] = true
		}
	}

	fmt.Println("\n--- Installing / Updating Files ---")
	installBase := opts.BaseDir
	binDir := filepath.Join(installBase, "bin")
	etcDir := filepath.Join(installBase, "etc")
	varDir := filepath.Join(installBase, "var")

	setupDirectories(binDir, etcDir, varDir)

	frontendInstalled, err := copyExecutablesFromDir(opts.SourceDir, binDir)
	if err != nil {
		return err
	}

	settingsPath := filepath.Join(etcDir, "visionbridge.settings")
	var groupWasSet, dsnWasSet bool
	if raw, err := os.ReadFile(settingsPath); err == nil {
		groupWasSet = fieldIsSet(raw, "connector", "group")
		dsnWasSet = fieldIsSet(raw, "database", "dsn")
	}

	setupConfig(etcDir)

	dbPath := filepath.Join(varDir, "visionbridge.db")
	dbConn, err := db.InitDB(dbPath)
	if err != nil {
		return fmt.Errorf("initialize database at %s: %w", dbPath, err)
	}
	if err := db.SetupTemplatesTable(dbConn); err != nil {
		dbConn.Close()
		return fmt.Errorf("setup templates table: %w", err)
	}
	if err := db.SetupTables(dbConn); err != nil {
		dbConn.Close()
		return fmt.Errorf("setup database tables: %w", err)
	}
	dbConn.Close()

	users := getEligibleUsers()
	selectedUser := existingUser
	if selectedUser == "" {
		if opts.AutoYes {
			selectedUser = "visionbridge"
		} else {
			selectedUser = promptUser(users)
		}
	} else {
		fmt.Printf("Preserving existing service user: %s\n", selectedUser)
	}

	setupUserAndSettings(installBase, etcDir, varDir, selectedUser, groupWasSet, dsnWasSet)

	if !isUpdate {
		fmt.Println("Removing pipewire packages (avoiding PulseAudio loopback conflicts)...")
		_ = exec.Command("apt-get", "purge", "-y", "pipewire", "wireplumber", "pipewire-pulse", "pipewire-audio").Run()
		_ = exec.Command("apt-get", "autoremove", "-y").Run()
	}

	// CRITICAL AUDIO CONSTRAINT: always disable lingering across system users.
	disableAudioLingering(users, selectedUser)

	if !isUpdate && !opts.AutoYes {
		promptChromiumInstall()
	}

	generateSystemdService(selectedUser, installBase, opts.SystemdDir, frontendInstalled)

	fmt.Println("\n--- Post-Deploy Verification ---")
	postFindings := RunDoctor(opts, selectedUser, true)
	postErrors, _ := printFindings(postFindings)
	if postErrors > 0 {
		return fmt.Errorf("post-deploy verification found %d error(s)", postErrors)
	}

	if opts.NoStart {
		fmt.Println("\nSkipping service start (--no-start).")
		return nil
	}

	var toStart []string
	if isUpdate && len(wasActive) > 0 {
		for _, u := range []string{"visionbridge-mediamtx.service", "visionbridge.service", "visionbridge-frontend.service"} {
			if wasActive[u] {
				if u == "visionbridge-frontend.service" && !frontendInstalled {
					continue
				}
				toStart = append(toStart, u)
			}
		}
	} else {
		if _, err := os.Stat(filepath.Join(opts.SystemdDir, "visionbridge-mediamtx.service")); err == nil {
			toStart = append(toStart, "visionbridge-mediamtx.service")
		}
		toStart = append(toStart, "visionbridge.service")
		if frontendInstalled {
			toStart = append(toStart, "visionbridge-frontend.service")
		}
	}

	if len(toStart) > 0 {
		fmt.Println("\n--- Starting Services ---")
		healthURL := ""
		if cfg, err := config.LoadConfig(settingsPath); err == nil {
			bind := cfg.ControlAPI.BindAddr
			if bind == "" || bind == "0.0.0.0" {
				bind = "127.0.0.1"
			} else if bind == "::" {
				bind = "::1"
			}
			port := cfg.ControlAPI.Port
			if port == "" {
				port = "8770"
			}
			healthURL = fmt.Sprintf("http://%s/health", net.JoinHostPort(bind, port))
		}
		if err := startAndVerifyServices(toStart, healthURL); err != nil {
			return err
		}
	}

	fmt.Printf("\nVLX_VisionBridge %s completed successfully!\n", modeLabel)
	return nil
}
