package engine

import "github.com/user/VLX_VisionBridge/internal/models"

// Dispatch executes a control command through the same handler used by the IPC
// connector, so the HTTP control API reuses the proven, atomic config-editing
// and live-apply paths rather than duplicating them.
func (pm *ProcessManager) Dispatch(cmd ControlCommand) {
	pm.handleControlCommand(cmd)
}

// ConfigSnapshot returns a deep copy of the engine's current in-memory configuration
// for read-only status reporting. It is taken under the manager lock.
func (pm *ProcessManager) ConfigSnapshot() models.Config {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.config == nil {
		return models.Config{}
	}
	snap := *pm.config
	if len(pm.config.Output.Destinations) > 0 {
		snap.Output.Destinations = append([]string(nil), pm.config.Output.Destinations...)
	}
	if len(pm.config.Egress.Targets) > 0 {
		snap.Egress.Targets = make(map[string]models.EgressTarget, len(pm.config.Egress.Targets))
		for k, v := range pm.config.Egress.Targets {
			snap.Egress.Targets[k] = v
		}
	}
	return snap
}
