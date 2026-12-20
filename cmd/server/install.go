package main

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/user/VLX_VisionBridge/configs"
	"github.com/user/VLX_VisionBridge/internal/db"
	"gopkg.in/yaml.v3"
)

func parseEligibleUsers(data []byte) []string {
	var users []string
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		parts := strings.Split(line, ":")
		if len(parts) >= 7 {
			uid, _ := strconv.Atoi(parts[2])
			shell := parts[6]
			if uid >= 1000 && (shell == "/bin/bash" || shell == "/bin/zsh") {
				users = append(users, parts[0])
			}
		}
	}
	return users
}

func getEligibleUsers() []string {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return nil
	}
	return parseEligibleUsers(data)
}

// writeFileAtomic writes data to path via a sibling temp file + atomic rename,
// preserving existing file permissions when the destination already exists.
func writeFileAtomic(path string, data []byte, defaultPerm os.FileMode) error {
	perm := defaultPerm
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".vlx-cfg-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func addMissingKeys(dest, tmpl *yaml.Node) {
	if tmpl.Kind == yaml.MappingNode && dest.Kind == yaml.MappingNode {
		if len(tmpl.Content) == 0 {
			return
		}
		destMap := make(map[string]int, len(dest.Content)/2)
		for j := 0; j+1 < len(dest.Content); j += 2 {
			destMap[dest.Content[j].Value] = j
		}

		newContent := make([]*yaml.Node, 0, len(tmpl.Content))
		for i := 0; i+1 < len(tmpl.Content); i += 2 {
			tmplKey := tmpl.Content[i]
			tmplVal := tmpl.Content[i+1]

			if j, found := destMap[tmplKey.Value]; found {
				dstKey := dest.Content[j]
				dstVal := dest.Content[j+1]

				if dstKey.HeadComment == "" && tmplKey.HeadComment != "" {
					dstKey.HeadComment = tmplKey.HeadComment
				}
				if dstKey.LineComment == "" && tmplKey.LineComment != "" {
					dstKey.LineComment = tmplKey.LineComment
				}
				if dstKey.FootComment == "" && tmplKey.FootComment != "" {
					dstKey.FootComment = tmplKey.FootComment
				}

				if tmplVal.Kind == yaml.MappingNode && dstVal.Kind == yaml.MappingNode {
					addMissingKeys(dstVal, tmplVal)
				} else if dstVal.LineComment == "" && tmplVal.LineComment != "" {
					dstVal.LineComment = tmplVal.LineComment
				}
				newContent = append(newContent, dstKey, dstVal)
			} else {
				newContent = append(newContent, tmplKey, tmplVal)
			}
		}
		dest.Content = newContent
	}
}

func extractKeyValKey(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", false
	}
	idx := strings.IndexByte(trimmed, '=')
	if idx <= 0 {
		return "", false
	}
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(trimmed[:idx]), "export "))
	if key == "" || strings.ContainsAny(key, " \t:") {
		return "", false
	}
	return key, true
}

func mergeKeyValueContent(templateStr, targetStr string) string {
	targetLines := strings.Split(strings.ReplaceAll(targetStr, "\r\n", "\n"), "\n")
	userLinesByKey := make(map[string]string)
	for _, l := range targetLines {
		if key, ok := extractKeyValKey(l); ok {
			if _, exists := userLinesByKey[key]; !exists {
				userLinesByKey[key] = l
			}
		}
	}

	tmplLines := strings.Split(strings.ReplaceAll(templateStr, "\r\n", "\n"), "\n")
	outLines := make([]string, 0, len(tmplLines))
	for _, l := range tmplLines {
		if key, ok := extractKeyValKey(l); ok {
			if userLine, exists := userLinesByKey[key]; exists {
				outLines = append(outLines, userLine)
			} else {
				outLines = append(outLines, l)
			}
		} else {
			outLines = append(outLines, l)
		}
	}

	res := strings.Join(outLines, "\n")
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func copyKeyValueTemplate(templateContent []byte, destPath string) error {
	if _, err := os.Stat(destPath); os.IsNotExist(err) {
		return writeFileAtomic(destPath, templateContent, 0600)
	}
	existingContent, err := os.ReadFile(destPath)
	if err != nil {
		return err
	}
	merged := mergeKeyValueContent(string(templateContent), string(existingContent))
	return writeFileAtomic(destPath, []byte(merged), 0600)
}

func copyTemplate(templateContent []byte, destPath string) error {
	if _, err := os.Stat(destPath); os.IsNotExist(err) {
		return writeFileAtomic(destPath, templateContent, 0600)
	}

	existingContent, err := os.ReadFile(destPath)
	if err != nil {
		return err
	}

	var tmplNode yaml.Node
	if err := yaml.Unmarshal(templateContent, &tmplNode); err != nil {
		return err
	}
	var destNode yaml.Node
	if err := yaml.Unmarshal(existingContent, &destNode); err != nil {
		return err
	}

	if len(tmplNode.Content) > 0 && len(destNode.Content) > 0 {
		if destNode.HeadComment == "" {
			destNode.HeadComment = tmplNode.HeadComment
		}
		if destNode.Content[0].HeadComment == "" {
			destNode.Content[0].HeadComment = tmplNode.Content[0].HeadComment
		}
		addMissingKeys(destNode.Content[0], tmplNode.Content[0])
	}

	out, err := yaml.Marshal(&destNode)
	if err != nil {
		return err
	}

	return writeFileAtomic(destPath, out, 0600)
}

func setupDirectories(binDir, etcDir, varDir string) {
	if err := os.MkdirAll(binDir, 0755); err != nil {
		log.Fatalf("Failed to create bin dir: %v", err)
	}
	if err := os.MkdirAll(etcDir, 0750); err != nil {
		log.Fatalf("Failed to create etc dir: %v", err)
	}
	_ = os.Chmod(etcDir, 0750)
	if err := os.MkdirAll(varDir, 0750); err != nil {
		log.Fatalf("Failed to create var dir: %v", err)
	}
	_ = os.Chmod(varDir, 0750)
}

func copyExecutable(binDir string) bool {
	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Failed to get executable path: %v", err)
	}

	destExe := filepath.Join(binDir, "VLX_VisionBridge")
	exeData, err := os.ReadFile(exePath)
	if err != nil {
		log.Fatalf("Failed to read executable: %v", err)
	}
	if err := os.WriteFile(destExe, exeData, 0755); err != nil {
		log.Fatalf("Failed to write executable: %v", err)
	}
	fmt.Println("Copied executable to", destExe)

	frontendInstalled := false
	frontendExePath := filepath.Join(filepath.Dir(exePath), "VLX_VisionBridge_frontend")
	frontendDestExe := filepath.Join(binDir, "VLX_VisionBridge_frontend")
	frontendExeData, err := os.ReadFile(frontendExePath)
	if err == nil {
		if err := os.WriteFile(frontendDestExe, frontendExeData, 0755); err != nil {
			log.Printf("Warning: Failed to write frontend executable: %v", err)
		} else {
			fmt.Println("Copied frontend executable to", frontendDestExe)
			frontendInstalled = true
		}
	} else {
		log.Printf("Warning: Failed to read frontend executable (it may not exist in the same directory): %v", err)
	}
	return frontendInstalled
}

func setupConfig(etcDir string) {
	configPath := filepath.Join(etcDir, "visionbridge.settings")
	if err := copyTemplate(configs.SettingsTemplate, configPath); err != nil {
		log.Fatalf("Failed to handle visionbridge.settings: %v", err)
	}
	_ = os.Chmod(configPath, 0600)
	fmt.Println("Configured settings template at", configPath)

	frontendConfigPath := filepath.Join(etcDir, "frontend.settings")
	if err := copyKeyValueTemplate(configs.FrontendSettingsTemplate, frontendConfigPath); err != nil {
		log.Fatalf("Failed to handle frontend.settings: %v", err)
	}
	_ = os.Chmod(frontendConfigPath, 0600)
	fmt.Println("Configured frontend settings at", frontendConfigPath)
}

func promptChromiumInstall() {
	fmt.Print("\nDo you want to install Chromium for overlay support? (y/N): ")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Scan()
	choice := strings.TrimSpace(strings.ToLower(scanner.Text()))

	if choice == "y" || choice == "yes" {
		fmt.Println("Installing Chromium and GStreamer dependencies...")
		// update apt first
		if err := exec.Command("apt-get", "update").Run(); err != nil {
			log.Printf("Warning: Failed to run apt-get update: %v", err)
		}

		cmd := exec.Command("apt-get", "install", "-y", "chromium-common", "chromium", "chromium-headless-shell", "chromium-driver", "chromium-lwn4chrome", "chromium-sandbox", "chromium-shell", "gstreamer1.0-tools", "gstreamer1.0-plugins-base", "gstreamer1.0-plugins-good", "gstreamer1.0-plugins-bad", "gstreamer1.0-plugins-ugly", "gstreamer1.0-libav")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Printf("Warning: Failed to install Chromium dependencies: %v", err)
		} else {
			fmt.Println("Chromium installation complete.")
		}
	} else {
		fmt.Println("Skipping Chromium installation.")
	}
}

func promptUser(users []string) string {
	fmt.Println("\nSelect user to run VLX_VisionBridge:")
	fmt.Println("1) Create dedicated user (visionbridge) [default]")
	for i, u := range users {
		fmt.Printf("%d) Use existing user '%s'\n", i+2, u)
	}
	fmt.Print("Choice: ")

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Scan()
	choice := strings.TrimSpace(scanner.Text())

	selectedUser := "visionbridge"
	if choice != "" && choice != "1" && choice != "visionbridge" {
		idx, err := strconv.Atoi(choice)
		if err == nil && idx >= 2 && idx <= len(users)+1 {
			selectedUser = users[idx-2]
		} else if err != nil {
			found := false
			for _, u := range users {
				if choice == u {
					selectedUser = u
					found = true
					break
				}
			}
			if !found {
				fmt.Println("Invalid choice, defaulting to visionbridge.")
			}
		} else {
			fmt.Println("Invalid choice, defaulting to visionbridge.")
		}
	}

	fmt.Println("Selected user:", selectedUser)
	return selectedUser
}

// fieldIsSet reports whether the given dotted key path exists in the raw YAML
// content with a non-empty, non-null value. It must be called against the
// settings file content as it existed *before* copyTemplate/addMissingKeys
// runs, since that merge step already backfills missing keys with template
// defaults — by the time setupUserAndSettings runs, every key "exists," so
// checking presence after the merge can no longer tell a user-set value apart
// from a filled-in default.
func fieldIsSet(content []byte, path ...string) bool {
	var node yaml.Node
	if err := yaml.Unmarshal(content, &node); err != nil {
		return false
	}
	if node.Kind != yaml.DocumentNode || len(node.Content) == 0 {
		return false
	}
	current := node.Content[0]
	for _, key := range path {
		if current.Kind != yaml.MappingNode {
			return false
		}
		found := false
		for i := 0; i < len(current.Content); i += 2 {
			if current.Content[i].Value == key {
				current = current.Content[i+1]
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if current.Kind == yaml.ScalarNode {
		// Treat empty, explicit null (~/null), and the YAML null tag as "not set"
		// so the installer default is applied for these.
		if current.Value == "" || current.Tag == "!!null" {
			return false
		}
	}
	return true
}

func setupUserAndSettings(installBase, etcDir, varDir, selectedUser string, groupWasSet, dsnWasSet bool) {
	if selectedUser == "visionbridge" {
		cmd := exec.Command("id", "-u", "visionbridge")
		if err := cmd.Run(); err != nil {
			fmt.Println("Creating user visionbridge...")
			if err := exec.Command("useradd", "-m", "-s", "/bin/bash", "visionbridge").Run(); err != nil {
				log.Fatalf("Failed to create user visionbridge: %v", err)
			}
		}
	}

	settingsPath := filepath.Join(etcDir, "visionbridge.settings")
	existingContent, err := os.ReadFile(settingsPath)
	if err != nil {
		log.Fatalf("Failed to read visionbridge.settings: %v", err)
	}

	var destNode yaml.Node
	if err := yaml.Unmarshal(existingContent, &destNode); err != nil {
		log.Fatalf("Failed to unmarshal visionbridge.settings: %v", err)
	}

	if destNode.Kind == yaml.DocumentNode && len(destNode.Content) > 0 {
		mapping := destNode.Content[0]
		if mapping.Kind == yaml.MappingNode {
			// Update database DSN and connector group
			for i := 0; i < len(mapping.Content); i += 2 {
				if !dsnWasSet && mapping.Content[i].Value == "database" {
					dbMapping := mapping.Content[i+1]
					if dbMapping.Kind == yaml.MappingNode {
						for j := 0; j < len(dbMapping.Content); j += 2 {
							if dbMapping.Content[j].Value == "dsn" {
								dbMapping.Content[j+1].Value = "/opt/VLX_VisionBridge/var/visionbridge.db"
								break
							}
						}
					}
				}
				if !groupWasSet && mapping.Content[i].Value == "connector" {
					connectorMapping := mapping.Content[i+1]
					if connectorMapping.Kind == yaml.MappingNode {
						for j := 0; j < len(connectorMapping.Content); j += 2 {
							if connectorMapping.Content[j].Value == "group" {
								connectorMapping.Content[j+1].Value = selectedUser
								break
							}
						}
					}
				}
			}
		}
	}

	out, err := yaml.Marshal(&destNode)
	if err != nil {
		log.Fatalf("Failed to marshal visionbridge.settings: %v", err)
	}

	if err := writeFileAtomic(settingsPath, out, 0600); err != nil {
		log.Fatalf("Failed to write visionbridge.settings: %v", err)
	}
	fmt.Println("Updated visionbridge.settings")

	fmt.Println("Changing ownership of", installBase, "to", selectedUser)
	if err := exec.Command("chown", "-R", selectedUser+":"+selectedUser, installBase).Run(); err != nil {
		log.Fatalf("Failed to chown %s: %v", installBase, err)
	}

	// Best-effort: if the chatbridge user exists on the host, add it to selectedUser's group,
	// and if the frameflow group exists, add selectedUser to it so /opt/sockets/vlx_control.sock (0770)
	// is accessible regardless of installation order.
	if err := exec.Command("id", "-u", "chatbridge").Run(); err == nil {
		if err := exec.Command("usermod", "-a", "-G", selectedUser, "chatbridge").Run(); err != nil {
			log.Printf("Warning: Failed to add 'chatbridge' to '%s' group: %v", selectedUser, err)
		} else {
			fmt.Printf("Added user 'chatbridge' to '%s' group for IPC socket access.\n", selectedUser)
		}
	}
	if err := exec.Command("getent", "group", "frameflow").Run(); err == nil {
		if err := exec.Command("usermod", "-a", "-G", "frameflow", selectedUser).Run(); err != nil {
			log.Printf("Warning: Failed to add '%s' to 'frameflow' group: %v", selectedUser, err)
		} else {
			fmt.Printf("Added user '%s' to 'frameflow' group for /opt/sockets IPC access.\n", selectedUser)
		}
	}

	// Ensure /opt/sockets exists (0770, group frameflow if present) so VisionBridge can bind
	// vlx_control.sock and ChatBridge can mount ReadWritePaths without boot-order races.
	if err := os.MkdirAll("/opt/sockets", 0770); err != nil {
		log.Printf("Warning: Failed to create /opt/sockets: %v", err)
	} else {
		_ = os.Chmod("/opt/sockets", 0770)
		sockGroup := selectedUser
		if err := exec.Command("getent", "group", "frameflow").Run(); err == nil {
			sockGroup = "frameflow"
		}
		_ = exec.Command("chown", fmt.Sprintf("%s:%s", selectedUser, sockGroup), "/opt/sockets").Run()
	}
}

func Install() {
	fmt.Println("Starting installation of VLX_VisionBridge...")

	installBase := "/opt/VLX_VisionBridge"
	binDir := filepath.Join(installBase, "bin")
	etcDir := filepath.Join(installBase, "etc")
	varDir := filepath.Join(installBase, "var")

	setupDirectories(binDir, etcDir, varDir)

	frontendInstalled := copyExecutable(binDir)

	settingsPath := filepath.Join(etcDir, "visionbridge.settings")
	var groupWasSet, dsnWasSet bool
	if raw, err := os.ReadFile(settingsPath); err == nil {
		groupWasSet = fieldIsSet(raw, "connector", "group")
		dsnWasSet = fieldIsSet(raw, "database", "dsn")
	}
	// If the file doesn't exist yet, both flags stay false — correct, since on
	// a true fresh install nothing has been set and the defaults should apply.

	setupConfig(etcDir)

	dbPath := filepath.Join(varDir, "visionbridge.db")
	dbConn, err := db.InitDB(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database at %s: %v", dbPath, err)
	}
	if err := db.SetupTemplatesTable(dbConn); err != nil {
		log.Fatalf("Failed to setup templates table: %v", err)
	}
	if err := db.SetupTables(dbConn); err != nil {
		log.Fatalf("Failed to setup database tables: %v", err)
	}
	dbConn.Close()

	users := getEligibleUsers()
	selectedUser := promptUser(users)

	setupUserAndSettings(installBase, etcDir, varDir, selectedUser, groupWasSet, dsnWasSet)

	fmt.Println("Removing pipewire and disabling lingering for users...")
	if err := exec.Command("apt-get", "purge", "-y", "pipewire", "wireplumber", "pipewire-pulse", "pipewire-audio").Run(); err != nil {
		log.Printf("Warning: Failed to purge pipewire packages: %v", err)
	}
	if err := exec.Command("apt-get", "autoremove", "-y").Run(); err != nil {
		log.Printf("Warning: Failed to autoremove packages: %v", err)
	}

	// CRITICAL AUDIO CONSTRAINT: Do NOT remove disable-linger across all system users.
	// Any user with systemd lingering enabled can spawn background user audio daemons
	// that conflict with and destabilize VisionBridge's isolated PulseAudio loopback.
	for _, u := range users {
		_ = exec.Command("loginctl", "disable-linger", u).Run()
	}
	if selectedUser != "visionbridge" {
		_ = exec.Command("loginctl", "disable-linger", "visionbridge").Run()
	}
	_ = exec.Command("loginctl", "disable-linger", selectedUser).Run()

	promptChromiumInstall()

	generateSystemdService(selectedUser, installBase, frontendInstalled)

	fmt.Println("Installation complete.")
}

// GenerateBackendSystemdUnit renders the hardened systemd unit for VLX_VisionBridge.
// Note: ProtectHome, PrivateTmp, and MemoryDenyWriteExecute are intentionally omitted
// because headless Chromium uses $HOME + V8 JIT, GStreamer uses ORC JIT, and Xvfb/PulseAudio
// share /tmp sockets within the service.
func GenerateBackendSystemdUnit(selectedUser, installBase string) string {
	return fmt.Sprintf(`[Unit]
Description=VLX VisionBridge Service
After=network-online.target sound.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
WorkingDirectory=%s
Environment="DISPLAY=:99"
ExecStart=%s/bin/VLX_VisionBridge
Restart=always
RestartSec=3

# Safe systemd hardening (Chromium V8 JIT + GStreamer ORC + Xvfb/PulseAudio compatible)
UMask=0007
NoNewPrivileges=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectClock=true
ProtectHostname=true
RestrictSUIDSGID=true
LockPersonality=true

[Install]
WantedBy=multi-user.target
`, selectedUser, selectedUser, installBase, installBase)
}

// GenerateFrontendSystemdUnit renders the hardened systemd unit for VLX_VisionBridge_frontend.
func GenerateFrontendSystemdUnit(selectedUser, installBase, frontendSettingsPath string) string {
	return fmt.Sprintf(`[Unit]
Description=VLX VisionBridge Web Control Panel
After=network-online.target visionbridge.service
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
WorkingDirectory=%s
ExecStart=%s/bin/VLX_VisionBridge_frontend -config %s
Restart=always
RestartSec=3

# Systemd sandboxing (read-only pure Go reverse proxy)
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
UMask=0077
NoNewPrivileges=true
CapabilityBoundingSet=
AmbientCapabilities=
MemoryDenyWriteExecute=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
RestrictNamespaces=true
RestrictRealtime=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources

[Install]
WantedBy=multi-user.target
`, selectedUser, selectedUser, installBase, installBase, frontendSettingsPath)
}

// GenerateMediaMTXEgressSystemdUnit renders the hardened single-instance MediaMTX egress unit
// (replacing the legacy mediamtx_live/mediamtx_offline dual-service CGI pattern).
func GenerateMediaMTXEgressSystemdUnit(serviceUser, mediaMTXDir, configPath string) string {
	return fmt.Sprintf(`[Unit]
Description=VLX VisionBridge MediaMTX Egress Sidecar
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
User=%s
Group=%s
WorkingDirectory=%s
ExecStart=%s/mediamtx %s
Restart=on-failure
RestartSec=6s

# Systemd sandboxing (modern replacement for deprecated InaccessibleDirectories/ReadWriteDirectories)
ProtectSystem=strict
ReadWritePaths=%s
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
UMask=0027
NoNewPrivileges=true
CapabilityBoundingSet=
AmbientCapabilities=
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
RestrictNamespaces=true
RestrictRealtime=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
SystemCallArchitectures=native
SystemCallErrorNumber=EPERM
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources

[Install]
WantedBy=multi-user.target
`, serviceUser, serviceUser, mediaMTXDir, mediaMTXDir, configPath, mediaMTXDir)
}

// SyncSystemdUnitFile compares content against unitPath and atomically writes
// the unit file (0644) only if missing or changed, returning ("created"|"updated"|"unchanged", changed, err).
func SyncSystemdUnitFile(unitPath, content string) (string, bool, error) {
	existing, err := os.ReadFile(unitPath)
	if err == nil {
		if string(existing) == content {
			return "unchanged", false, nil
		}
		if writeErr := writeFileAtomic(unitPath, []byte(content), 0644); writeErr != nil {
			return "", false, writeErr
		}
		_ = os.Chmod(unitPath, 0644)
		return "updated", true, nil
	}
	if !os.IsNotExist(err) {
		return "", false, err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0755); err != nil {
		return "", false, err
	}
	if writeErr := writeFileAtomic(unitPath, []byte(content), 0644); writeErr != nil {
		return "", false, writeErr
	}
	_ = os.Chmod(unitPath, 0644)
	return "created", true, nil
}

func generateSystemdService(selectedUser, installBase string, frontendInstalled bool) {
	fmt.Println("Synchronizing systemd units for user:", selectedUser)

	updatedUnits := make([]string, 0, 3)
	syncUnit := func(unitPath, unitName, content string) {
		status, changed, err := SyncSystemdUnitFile(unitPath, content)
		if err != nil {
			log.Printf("Warning: Failed to sync systemd unit %s: %v", unitPath, err)
			return
		}
		fmt.Printf("Systemd unit %s (%s): %s\n", unitName, unitPath, status)
		if changed {
			updatedUnits = append(updatedUnits, unitName)
		}
	}

	syncUnit(
		"/etc/systemd/system/visionbridge.service",
		"visionbridge.service",
		GenerateBackendSystemdUnit(selectedUser, installBase),
	)

	if frontendInstalled {
		frontendSettings := filepath.Join(installBase, "etc", "frontend.settings")
		syncUnit(
			"/etc/systemd/system/visionbridge-frontend.service",
			"visionbridge-frontend.service",
			GenerateFrontendSystemdUnit(selectedUser, installBase, frontendSettings),
		)
	}

	// If the single-instance MediaMTX egress unit is already deployed on this host,
	// keep its hardening directives synchronized on every install/upgrade without
	// interfering with legacy mediamtx_live/mediamtx_offline units.
	egressUnitPath := "/etc/systemd/system/visionbridge-mediamtx.service"
	if _, err := os.Stat(egressUnitPath); err == nil {
		egressCfg := filepath.Join(installBase, "etc", "mediamtx_visionbridge.settings")
		if _, cfgErr := os.Stat(egressCfg); cfgErr != nil {
			egressCfg = "/opt/mediamtx/mediamtx_visionbridge.settings"
		}
		egressUser := selectedUser
		if exec.Command("id", "-u", "frameflow").Run() == nil {
			egressUser = "frameflow"
		}
		syncUnit(
			egressUnitPath,
			"visionbridge-mediamtx.service",
			GenerateMediaMTXEgressSystemdUnit(egressUser, "/opt/mediamtx", egressCfg),
		)
	}

	if len(updatedUnits) > 0 {
		if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
			log.Printf("Warning: Failed to reload systemd daemon: %v", err)
		}
		for _, u := range updatedUnits {
			if err := exec.Command("systemctl", "enable", u).Run(); err != nil {
				log.Printf("Warning: Failed to enable %s: %v", u, err)
			}
			if exec.Command("systemctl", "is-active", "--quiet", u).Run() == nil {
				fmt.Printf("  Note: %s is currently active with an older unit definition — run: systemctl restart %s\n", u, u)
			}
		}
	}
}
