package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/user/VLX_VisionBridge/internal/db"
	"gopkg.in/yaml.v3"
)

var configMutex sync.Mutex

func resolveConfigPath() string {
	envPath := os.Getenv("CONFIG_PATH")
	if envPath != "" {
		return envPath
	}
	if _, err := os.Stat("configs/visionbridge.settings"); err == nil {
		return "configs/visionbridge.settings"
	}
	return "/opt/VLX_VisionBridge/etc/visionbridge.settings"
}

type ControlPayload struct {
	Enabled bool   `json:"enabled"`
	Text    string `json:"text"`
	SetPath bool   `json:"set_path,omitempty"`
}

type ControlCommand struct {
	EventID   string         `json:"event_id"`
	Timestamp int64          `json:"timestamp"`
	Action    string         `json:"action"`
	Target    string         `json:"target"`
	Payload   ControlPayload `json:"payload"`
}

func (pm *ProcessManager) StartConnectorListener() {
	pm.mu.Lock()
	cfg := pm.config
	pm.mu.Unlock()

	if cfg != nil && !cfg.Connector.IPCControlIn {
		log.Println("IPC Control Inbound directive is disabled in configuration. Bypassing connector listener.")
		return
	}

	sockPath := "/opt/sockets/vlx_control.sock"
	groupName := "frameflow"
	if cfg != nil && cfg.Connector.ControlSocket != "" {
		sockPath = cfg.Connector.ControlSocket
	}
	if cfg != nil && cfg.Connector.Group != "" {
		groupName = cfg.Connector.Group
	}

	// Purge stale socket descriptors to prevent binding collisions
	if _, err := os.Stat(sockPath); err == nil {
		if err := os.Remove(sockPath); err != nil {
			log.Printf("Failed to purge stale vlx_control socket at %s: %v", sockPath, err)
		}
	}

	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		log.Printf("Failed to bind vlx_control IPC listener: %v", err)
		return
	}
	defer listener.Close()

	if err := os.Chmod(sockPath, 0770); err != nil {
		log.Printf("Warning: Unable to assign permissions on socket descriptor %s: %v", sockPath, err)
	}

	// Use current process UID (never hardcode "visionbridge") so custom service users
	// don't fail chown with EPERM when running non-root.
	uid := os.Getuid()
	gid := -1

	g, err := user.LookupGroup(groupName)
	if err != nil {
		log.Printf("Warning: System group '%s' unresolved, bypassing GID ownership assignment.", groupName)
	} else {
		if parsedGID, err := strconv.Atoi(g.Gid); err == nil {
			gid = parsedGID
		}
	}

	if gid != -1 {
		if err := os.Chown(sockPath, uid, gid); err != nil {
			log.Printf("Warning: Failed to execute ownership assignment on socket %s: %v", sockPath, err)
		} else {
			log.Printf("Socket %s ownership explicitly bound to UID %d, GID %d", sockPath, uid, gid)
		}
	}

	log.Printf("IPC socket active. Listening for control directives on %s", sockPath)

	// Close the listener cleanly when ProcessManager.Stop() cancels pm.ctx.
	pm.mu.Lock()
	ctx := pm.ctx
	pm.mu.Unlock()
	if ctx != nil {
		go func() {
			<-ctx.Done()
			_ = listener.Close()
		}()
	}

	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || (ctx != nil && ctx.Err() != nil) {
				log.Printf("IPC socket listener %s stopped cleanly.", sockPath)
				return
			}
			log.Printf("Failed to accept inbound vlx_control connection stream: %v", err)
			time.Sleep(50 * time.Millisecond)
			continue
		}

		go func(c net.Conn) {
			defer c.Close()
			decoder := json.NewDecoder(c)
			for {
				var cmd ControlCommand
				if err := decoder.Decode(&cmd); err != nil {
					if !errors.Is(err, io.EOF) {
						log.Printf("JSON payload decoding failure from vlx_control IPC: %v", err)
					}
					break
				}

				log.Printf("Received control command via IPC: %+v", cmd)

				pm.handleControlCommand(cmd)

				log.Printf("Execution of control command '%s' for target '%s' completed successfully.", cmd.Action, cmd.Target)
			}
		}(conn)
	}
}

// parseLayerIndex validates a Z-layer numeric index in [0, 12].
func parseLayerIndex(raw string) (int, bool) {
	idx, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || idx < 0 || idx > 12 {
		return 0, false
	}
	return idx, true
}

func (pm *ProcessManager) handleControlCommand(cmd ControlCommand) {
	if cmd.Action == "set_input_state" && cmd.Target == "stream" {
		pm.mu.Lock()
		log.Printf("Stream output runtime active state requested to transition: %v", cmd.Payload.Enabled)
		if pm.config != nil {
			pm.config.Output.Active = cmd.Payload.Enabled
		}

		// Hard termination of GStreamer process to immediately halt stream broadcast
		if !cmd.Payload.Enabled && pm.cmd != nil && pm.cmd.Process != nil {
			log.Println("Executing SIGKILL on active GStreamer process to terminate stream transmission...")
			pm.intentionalStop = true
			_ = pm.cmd.Process.Kill()
		}
		if pm.cond != nil {
			pm.cond.Broadcast()
		}
		pm.mu.Unlock()

		if err := pm.writeSettingsScalar([]string{"output", "active"}, strconv.FormatBool(cmd.Payload.Enabled)); err != nil {
			log.Printf("Failed to persist stream active state to configuration file: %v", err)
		}
		return
	}

	if cmd.Action == "set_input_state" {
		if strings.HasPrefix(cmd.Target, "overlay@layer") {
			idStr := strings.TrimPrefix(cmd.Target, "overlay@layer")
			layerIdx, ok := parseLayerIndex(idStr)
			if !ok {
				log.Printf("Rejected invalid overlay layer target: %q", cmd.Target)
				return
			}
			zLayer := fmt.Sprintf("z%d", layerIdx)

			err := pm.mutateConfigYAML(func(node *yaml.Node) error {
				chromMap := findChromiumSourceNode(node)
				if chromMap == nil {
					return fmt.Errorf("live config has no input.chromium_source block")
				}
				activeKey := fmt.Sprintf("%s_active", zLayer)
				pathKey := fmt.Sprintf("%s_path", zLayer)
				activeVal := "false"
				if cmd.Payload.Enabled {
					activeVal = "true"
				}
				shouldSetPath := cmd.Payload.SetPath || cmd.Payload.Text != ""
				foundActive := false
				foundPath := false
				for k := 0; k+1 < len(chromMap.Content); k += 2 {
					if chromMap.Content[k].Value == activeKey {
						chromMap.Content[k+1].Tag = ""
						chromMap.Content[k+1].Value = activeVal
						foundActive = true
					}
					if shouldSetPath && chromMap.Content[k].Value == pathKey {
						chromMap.Content[k+1].Tag = ""
						chromMap.Content[k+1].Value = cmd.Payload.Text
						foundPath = true
					}
				}
				if !foundActive {
					chromMap.Content = append(chromMap.Content,
						&yaml.Node{Kind: yaml.ScalarNode, Value: activeKey},
						&yaml.Node{Kind: yaml.ScalarNode, Value: activeVal},
					)
				}
				if shouldSetPath && !foundPath {
					chromMap.Content = append(chromMap.Content,
						&yaml.Node{Kind: yaml.ScalarNode, Value: pathKey},
						&yaml.Node{Kind: yaml.ScalarNode, Value: cmd.Payload.Text},
					)
				}
				return nil
			})
			if err != nil {
				log.Printf("Failed to update configuration for %s: %v", zLayer, err)
				return
			}
			log.Printf("Updated configuration for %s (Enabled: %v)", zLayer, cmd.Payload.Enabled)

		} else if strings.HasPrefix(cmd.Target, "volume@layer") {
			idStr := strings.TrimPrefix(cmd.Target, "volume@layer")
			layerIdx, ok := parseLayerIndex(idStr)
			if !ok {
				log.Printf("Rejected invalid volume layer target: %q", cmd.Target)
				return
			}
			vol, err := strconv.Atoi(strings.TrimSpace(cmd.Payload.Text))
			if err != nil {
				log.Printf("Rejected non-numeric volume %q for target %q", cmd.Payload.Text, cmd.Target)
				return
			}
			if vol < 0 {
				vol = 0
			} else if vol > 100 {
				vol = 100
			}
			zLayer := fmt.Sprintf("z%d", layerIdx)
			wsCmd := map[string]interface{}{
				"layer":  zLayer,
				"action": "volume",
				"volume": vol,
			}
			pm.broadcastWSMessage(wsCmd)

			if err := pm.writeSettingsScalar([]string{"input", "chromium_source", fmt.Sprintf("%s_volume", zLayer)}, strconv.Itoa(vol)); err != nil {
				log.Printf("Failed to persist layer %s volume to configuration file: %v", zLayer, err)
			}
		}
	} else if cmd.Action == "set_egress_state" {
		if err := pm.SetEgressTargetState(cmd.Target, cmd.Payload.Enabled); err != nil {
			log.Printf("Failed to switch egress target %q to enabled=%v: %v", cmd.Target, cmd.Payload.Enabled, err)
		}
	} else if cmd.Action == "trigger_alert" {
		log.Printf("trigger_alert event directive received for target %s, text payload: %s", cmd.Target, cmd.Payload.Text)
	} else if cmd.Action == "reload" && cmd.Target == "chromium" {
		log.Println("Executing manual restart of Chromium DOM rendering engine via IPC directive")
		pm.ReloadChromium()
	} else if cmd.Action == "apply_template" {
		templateName := cmd.Payload.Text
		log.Printf("Applying Z-layout template '%s' via IPC directive", templateName)
		if err := pm.applyLayoutTemplate(templateName); err != nil {
			log.Printf("Failed to apply layout template '%s': %v", templateName, err)
		} else {
			log.Printf("Layout template '%s' applied; watcher will hot-reload the new layout", templateName)
		}
	} else {
		log.Printf("Unrecognized control action directive received: %s", cmd.Action)
	}
}

// mappingValue returns the value node for key within a YAML mapping node, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// findChromiumSourceNode returns the value node of the chromium_source mapping,
// whether it sits at the document top level or nested under input:. This lets a
// template be either a chromium_source-only file or a full settings-shaped file.
func findChromiumSourceNode(root *yaml.Node) *yaml.Node {
	if root == nil || len(root.Content) == 0 {
		return nil
	}
	doc := root.Content[0]
	if n := mappingValue(doc, "chromium_source"); n != nil {
		return n
	}
	if input := mappingValue(doc, "input"); input != nil {
		if n := mappingValue(input, "chromium_source"); n != nil {
			return n
		}
	}
	return nil
}

// applyLayoutTemplate copies the chromium_source (Z-layout) block from a named
// template (either from the database, or falling back to a file) into the live
// settings file. The write is atomic (temp + rename), so the existing config
// watcher detects the change and hot-reloads the new layout.
func (pm *ProcessManager) applyLayoutTemplate(templateName string) error {
	name := filepath.Base(strings.TrimSpace(templateName))
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid template name %q", templateName)
	}

	var templateData []byte
	configPath := resolveConfigPath()

	// 1. Try to load from the Database first (exact name, or without .yaml/.yml extension)
	var dbYaml string
	var err error
	if pm.db != nil {
		dbYaml, err = db.GetTemplate(pm.db, name)
		if err != nil {
			trimmed := strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
			if trimmed != name && trimmed != "" {
				dbYaml, err = db.GetTemplate(pm.db, trimmed)
			}
		}
	} else {
		err = fmt.Errorf("database not configured")
	}
	if err == nil {
		templateData = []byte(dbYaml)
	} else {
		// 2. Fallback to file system if not found in DB (exact name, .yaml, or .yml)
		configDir := filepath.Dir(configPath)
		templatePath := filepath.Join(configDir, name)
		templateData, err = os.ReadFile(templatePath)
		if err != nil && !strings.HasSuffix(strings.ToLower(name), ".yaml") && !strings.HasSuffix(strings.ToLower(name), ".yml") {
			for _, ext := range []string{".yaml", ".yml"} {
				if altData, altErr := os.ReadFile(filepath.Join(configDir, name+ext)); altErr == nil {
					templateData = altData
					err = nil
					break
				}
			}
		}
		if err != nil {
			return fmt.Errorf("template %q not found in DB or filesystem: %w", name, err)
		}
	}

	return pm.ApplyChromiumTemplateYAML(templateData)
}

// mutateConfigYAML performs a thread-safe, atomic read-modify-write of the live
// YAML settings file using a temporary file and rename.
func (pm *ProcessManager) mutateConfigYAML(mutator func(root *yaml.Node) error) error {
	configMutex.Lock()
	defer configMutex.Unlock()

	configPath := resolveConfigPath()
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}

	if err := mutator(&node); err != nil {
		return err
	}

	out, err := yaml.Marshal(&node)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	perm := os.FileMode(0600)
	if info, statErr := os.Stat(configPath); statErr == nil {
		perm = info.Mode().Perm()
	}

	tmp, err := os.CreateTemp(filepath.Dir(configPath), ".visionbridge-cfg-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpFile := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpFile)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpFile, configPath); err != nil {
		return fmt.Errorf("rename temp config: %w", err)
	}
	cleanup = false

	return nil
}

// writeSettingsScalar performs an atomic YAML node mutation for a given nested key path.
func (pm *ProcessManager) writeSettingsScalar(keys []string, value string) error {
	if len(keys) == 0 {
		return nil
	}
	return pm.mutateConfigYAML(func(node *yaml.Node) error {
		current := node
		if current.Kind == yaml.DocumentNode && len(current.Content) > 0 {
			current = current.Content[0]
		}

		for i, key := range keys {
			if i == len(keys)-1 {
				found := false
				for j := 0; j+1 < len(current.Content); j += 2 {
					if current.Content[j].Value == key {
						current.Content[j+1].Value = value
						if value == "null" {
							current.Content[j+1].Tag = "!!null"
						} else {
							current.Content[j+1].Tag = ""
						}
						found = true
						break
					}
				}
				if !found {
					valNode := &yaml.Node{Kind: yaml.ScalarNode, Value: value}
					if value == "null" {
						valNode.Tag = "!!null"
					}
					current.Content = append(current.Content,
						&yaml.Node{Kind: yaml.ScalarNode, Value: key},
						valNode,
					)
				}
			} else {
				next := mappingValue(current, key)
				if next == nil {
					return fmt.Errorf("key path %v failed at %q", keys, key)
				}
				current = next
			}
		}
		return nil
	})
}

// SetOutputEncoding atomically updates output.video_tune and/or output.video_preset
// in visionbridge.settings. The config watcher picks up the change and performs a
// clean warm-restart of GStreamer without restarting Chromium.
func (pm *ProcessManager) SetOutputEncoding(videoTune, videoPreset string) error {
	if videoTune == "" && videoPreset == "" {
		return nil
	}
	return pm.mutateConfigYAML(func(node *yaml.Node) error {
		doc := node
		if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
			doc = doc.Content[0]
		}
		outMap := mappingValue(doc, "output")
		if outMap == nil {
			return fmt.Errorf("live config has no output block")
		}
		upsertScalar := func(key, val string) {
			for i := 0; i+1 < len(outMap.Content); i += 2 {
				if outMap.Content[i].Value == key {
					outMap.Content[i+1].Tag = ""
					outMap.Content[i+1].Value = val
					return
				}
			}
			outMap.Content = append(outMap.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: key},
				&yaml.Node{Kind: yaml.ScalarNode, Value: val},
			)
		}
		if videoTune != "" {
			upsertScalar("video_tune", videoTune)
		}
		if videoPreset != "" {
			upsertScalar("video_preset", videoPreset)
		}
		return nil
	})
}

// SetLayerGeometry atomically updates zN_x, zN_y, zN_width, and zN_height in
// visionbridge.settings. A nil pointer writes YAML null (Fullscreen / 0 default).
func (pm *ProcessManager) SetLayerGeometry(index int, x, y, width, height *int) error {
	if index < 0 || index > 12 {
		return fmt.Errorf("layer index %d out of range (0-12)", index)
	}
	zLayer := fmt.Sprintf("z%d", index)
	fields := map[string]*int{
		zLayer + "_x":      x,
		zLayer + "_y":      y,
		zLayer + "_width":  width,
		zLayer + "_height": height,
	}

	return pm.mutateConfigYAML(func(node *yaml.Node) error {
		chromMap := findChromiumSourceNode(node)
		if chromMap == nil {
			return fmt.Errorf("live config has no input.chromium_source block")
		}
		for key, ptr := range fields {
			valStr := "null"
			tagStr := "!!null"
			if ptr != nil {
				valStr = strconv.Itoa(*ptr)
				tagStr = "!!int"
			}
			found := false
			for k := 0; k+1 < len(chromMap.Content); k += 2 {
				if chromMap.Content[k].Value == key {
					chromMap.Content[k+1].Value = valStr
					chromMap.Content[k+1].Tag = tagStr
					found = true
					break
				}
			}
			if !found {
				chromMap.Content = append(chromMap.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Value: key},
					&yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Value: valStr},
				)
			}
		}
		return nil
	})
}