# VLX VisionBridge API & IPC Contract

> **Part of the VLX Stream Flow ecosystem — Composition tier.**

VLX VisionBridge acts as the headless video compositor. It accepts commands via a local Unix socket (`/opt/sockets/vlx_control.sock`, `0770`, group `frameflow`), which are usually issued by **ChatBridge** via the `ipc` transport.

---

## The IPC Contract

The payload sent over the Unix socket is newline-delimited JSON. When constructing `.json` commands in ChatBridge, ChatBridge wraps them automatically. You only need to know the `action`, `target`, and `payload` structures below.

### 1. Scene Switching (`apply_template`)

Loads a new Z-order layout template into VisionBridge, effectively changing the scene (e.g. from Camera 1 to Camera 2). The template file must exist in the VisionBridge configuration directory alongside the active settings file.

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "apply_template",
  "payload": {
    "text": "camera1_layout.yaml"
  }
}
```

### 2. Stream Egress Control (`set_input_state` → `stream`)

Enables or disables the final output (restream) from VisionBridge. Disabling it triggers an immediate `SIGKILL` to the egress GStreamer process.

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "set_input_state",
  "target": "stream",
  "payload": {
    "enabled": true
  }
}
```

### 3. Z-Layer Overlays (`set_input_state` → `overlay@layerN`)

Toggles the visibility of a specific Chromium Z-layer (where `layer1` maps to `z1` in VisionBridge config). Optionally, you can pass a `text` payload to update the URL/path of the layer when enabling it — for example, a **VLX PathFlow** Telemetry HUD (`/overlay/hud`) or Live Map (`/overlay/map?device=…|team=…|scope=all`) overlay on port `8010`:

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "set_input_state",
  "target": "overlay@layer2",
  "payload": {
    "enabled": true,
    "text": "http://127.0.0.1:8010/<path_prefix>/overlay/hud?device=backpack-01&speed=1&alt=1&pos=1"
  }
}
```

### 4. Z-Layer Volume (`set_input_state` → `volume@layerN`)

Adjusts the audio volume of a specific Chromium Z-layer in real time without restarting the layer.

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "set_input_state",
  "target": "volume@layer3",
  "payload": {
    "text": "75"
  }
}
```

### 5. Chromium Restart (`reload` → `chromium`)

Forces the headless Chromium DOM engine to restart entirely. Useful as a panic button if an overlay gets stuck.

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "reload",
  "target": "chromium"
}
```

### 6. Dynamic MediaMTX Egress Live / Offline (`set_egress_state`)

Toggles a named egress target defined under `egress.targets` in `visionbridge.settings` (e.g. `twitch`, `youtube`) by patching the local single-instance MediaMTX v3 REST API (`127.0.0.1:9999`) live without restarting MediaMTX or VisionBridge. The `enabled` flag is persisted atomically to `visionbridge.settings` (`0600`) and automatically reconciled at startup.

**ChatBridge Action Structure:**
```json
{
  "transport": "ipc",
  "action": "set_egress_state",
  "target": "twitch",
  "payload": {
    "enabled": true
  }
}
```

---

## Control API REST Surface (`127.0.0.1:8770`)

The always-on Control API (used by `VLX_VisionBridge_frontend`) exposes the following authenticated endpoints:

| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Unauthenticated health check (`{"status":"ok"}`). |
| `GET /api/status` | Full status of output (including `video_tune` and `video_preset`), Chromium compositor, all 13 Z-layers (`z0`–`z12`), and configured egress targets (stream keys redacted). |
| `POST /api/output` | Toggle `output.active` (`{"enabled":true}`). |
| `POST /api/output/encoding` | Update `output.video_tune` (`zerolatency` \| `broadcast` \| `broadcast-bframes`) and/or `output.video_preset` (`ultrafast`..`medium`), persisting atomically and triggering a warm GStreamer restart without restarting Chromium. |
| `GET /api/egress` | List configured MediaMTX egress targets (`name`, `path`, `enabled`, `configured`) without exposing stream keys. |
| `POST /api/egress` | Switch a named egress target Live/Offline (`{"target":"twitch","enabled":true}`) via MediaMTX v3 REST API and persist to config. |
| `POST /api/layer` | Toggle a Z-layer and optionally update its media path (`{"index":1,"enabled":true,"path":"webrtc.html?stream=cameraman_01"}`). |
| `POST /api/volume` | Update a Z-layer's volume 0–100 (`{"index":1,"volume":80}`). |
| `POST /api/layer/geometry` | Update a Z-layer's position and size, or `null` for Fullscreen (`{"index":1,"x":1400,"y":50,"width":480,"height":270}`). |
| `POST /api/chromium/reload` | Reload the headless Chromium compositor engine. |
| `GET /api/media` | List files and directories inside `input.media_folder_path` for quick UI autocomplete. |
| `GET /api/templates` | List layout templates from both SQLite and `.yaml` files in the config folder. |
| `POST /api/templates/save` | Snapshot current Z-layers to SQLite. |
| `POST /api/templates/save-file` | Export an existing SQLite template to `<name>.yaml` in the config folder. |
| `POST /api/templates/apply` | Apply a template from SQLite or disk `.yaml`. |
| `POST /api/templates/import-file` | Import a disk-only `.yaml` template into the SQLite database. |
| `POST /api/templates/delete` | Delete a template from SQLite. |
| `POST /api/shutdown` | Trigger graceful service shutdown (relaunched automatically in 3 s by systemd `Restart=always`). |

---

<sub>VLX VisionBridge is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
