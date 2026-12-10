# VLX VisionBridge API & IPC Contract

> **Part of the VLX Stream Flow ecosystem — Composition tier.**

VLX VisionBridge acts as the headless video compositor. It accepts commands via a local Unix socket (`/tmp/vlx_control.sock`), which are usually issued by **ChatBridge** via the `ipc` transport.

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

---

## Control API REST Surface (`127.0.0.1:8770`)

The always-on Control API (used by `VLX_VisionBridge_frontend`) exposes the following authenticated endpoints:

| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Unauthenticated health check (`{"status":"ok"}`). |
| `GET /api/status` | Full status of output, Chromium compositor, and all 13 Z-layers (`z0`–`z12`), including geometry (`x`, `y`, `width`, `height`). |
| `POST /api/output` | Toggle `output.active` or `input.chromium_source.active` (`{"target":"output\|chromium","active":true}`). |
| `POST /api/layer/toggle` | Toggle a Z-layer (`{"id":"z1","active":true}`). |
| `POST /api/layer/path` | Update a Z-layer's media path/URL (`{"id":"z1","path":"webrtc.html?stream=cameraman"}`). |
| `POST /api/layer/volume` | Update a Z-layer's volume 0–100 (`{"id":"z1","volume":80}`). |
| `POST /api/layer/geometry` | Update a Z-layer's position and size, or `null` for Fullscreen (`{"id":"z1","x":1400,"y":50,"width":480,"height":270}`). |
| `POST /api/chromium/reload` | Reload the headless Chromium compositor engine. |
| `GET /api/media` | List files and directories inside `input.media_folder_path` for quick UI autocomplete. |
| `GET /api/templates` | List layout templates from both SQLite and `.yaml` files in the config folder. |
| `POST /api/templates/save` | Snapshot current Z-layers to SQLite and `<name>.yaml`. |
| `POST /api/templates/apply` | Apply a template from SQLite or disk `.yaml`. |
| `POST /api/templates/import-file` | Import a disk-only `.yaml` template into the SQLite database. |
| `POST /api/templates/delete` | Delete a template from SQLite and disk. |
| `POST /api/shutdown` | Trigger graceful service shutdown (relaunched by systemd). |

---

<sub>VLX VisionBridge is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
