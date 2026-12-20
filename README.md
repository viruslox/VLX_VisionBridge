# VLX VisionBridge

> **Part of the [VLX Stream Flow](#the-vlx-stream-flow-ecosystem) ecosystem — the Composition tier.**
> A headless, high-performance Chromium-DOM scene compositor with a GStreamer capture core — "headless OBS" for remote VMs.

VLX VisionBridge is a headless Linux service written in Go. It uses a **DOM-dominant architecture**: all media rendering (videos, images, carousels, overlays) happens in the **Chromium DOM**, and **GStreamer** acts purely as a passive screen recorder — a static pipeline with `ximagesrc` (capturing the Xvfb display `:99`) and `pulsesrc` — that pushes the composited output to a local MediaMTX. Complex JS screen-capturing and dynamic GStreamer source switching are deliberately avoided.

Built for professional 24/7 broadcasting where configuration must be dynamic and resource use minimal. For the full system design, see **[ARCHITECTURE.md](ARCHITECTURE.md)**.

---

## The VLX Stream Flow ecosystem

VLX VisionBridge is one of four cooperating services in the **VLX Stream Flow** ecosystem — an end-to-end, self-hosted stack for IRL and studio broadcasting that runs from the field camera and GPS tracker all the way to the streaming platform.

| Project | Tier | Responsibility | |
| :--- | :--- | :--- | :--- |
| **[VLX FrameFlow](https://github.com/viruslox/VLX_FrameFlow)** | Edge & Transport | Bonded uplink (MLVPN + MPTCP), RK3588 SBC multi-camera SRT encode, local `gpsd` + OsmAnd telemetry sender, VPS relay | |
| **[VLX PathFlow](https://github.com/viruslox/VLX_PathFlow)** | Geospatial & Telemetry | OsmAnd/Traccar HTTP ingest, fleet & external trackers, teams, server-side exclusion zones, private ops map, modular HUD & map overlays | |
| **[VLX VisionBridge](https://github.com/viruslox/VLX_VisionBridge)** | Composition | Headless Chromium-DOM scene compositor + GStreamer capture → MediaMTX restream | **← this repository** |
| **[VLX ChatBridge](https://github.com/viruslox/VLX_ChatBridge)** | Control & Engagement | Twitch/YouTube events, Discord audio gateway, chat/alert overlays, and the ecosystem command router | |

```mermaid
%%{init: {'theme':'base','themeVariables':{'fontFamily':'ui-monospace, monospace'}}}%%
flowchart LR
    classDef ff  fill:#1f6f5c,stroke:#0b3b30,color:#fff;
    classDef pf  fill:#c2410c,stroke:#7c2d12,color:#fff;
    classDef vb  fill:#3b5bdb,stroke:#1e3a8a,color:#fff;
    classDef cb  fill:#7048e8,stroke:#3b2a86,color:#fff;
    classDef mtx fill:#b08900,stroke:#6b5300,color:#fff;
    classDef ext fill:#495057,stroke:#212529,color:#fff;

    subgraph EDGE["FIELD UNITS & TRACKERS"]
        FFC["FrameFlow Client (Fleet)<br/>cameraman · FFmpeg · gpsd"]:::ff
        EXT["External Trackers (Send-Only)<br/>Android / iOS · OsmAnd / Traccar"]:::ext
    end
    subgraph VPS["REFERENCE VPS · relay + geo + control + composite"]
        FFS["FrameFlow Server<br/>relay · firewall · peers.yaml"]:::ff
        RMTX(("MediaMTX ingest<br/>zero-drop fallback")):::mtx
        PF["PathFlow<br/>OsmAnd ingest · privacy zones<br/>teams · HUD & map overlays"]:::pf
        CB["ChatBridge<br/>events · audio · chat overlays · router"]:::cb
        VB["VisionBridge<br/>Chromium DOM · GStreamer"]:::vb
        VMTX(("MediaMTX egress<br/>RTMPS / TLS")):::mtx
    end
    subgraph PLAT["PLATFORMS"]
        TW["Twitch / YouTube"]:::ext
        DC["Discord"]:::ext
    end

    FFC  -- "SRT · bonded (MLVPN)" --> RMTX
    FFC  -- "OsmAnd HTTP (MLVPN :8010)" --> PF
    EXT  -- "OsmAnd HTTP (HTTPS + token)" --> PF
    FFC  -. "MLVPN tunnel 10.1.10.x" .- FFS
    FFS  -. "peers.yaml (fleet sync)" .- PF
    CB   -- "HTTP relay /api/v1/relay/*" --> FFS
    CB   -- "HTTP Control API :8780" --> PF
    PF   -- "HUD & Map overlays → Z-layer" --> VB
    RMTX -- "WebRTC/WHEP → Z-layer" --> VB
    CB   -- "IPC /opt/sockets/vlx_control.sock" --> VB
    VB   -- "RTMP 127.0.0.1:1999/streamout" --> VMTX
    VMTX -- "RTMPS" --> TW
    CB   -- "EventSub · Helix · API" --> TW
    CB   <-- "voice + chat" --> DC
```

**VisionBridge's role in the ecosystem:** VisionBridge is the compositor. It renders the FrameFlow camera feed (consumed as a Chromium **Z-layer** from the ingest MediaMTX) together with ChatBridge alert/chat overlays (`:8000`), PathFlow telemetry HUD / live map overlays (`:8010`), and local media into a single 24/7 scene, then screen-captures that scene with GStreamer and pushes it to its **local egress MediaMTX** (`rtmp://127.0.0.1:1999/streamout`), which restreams over RTMPS/TLS to Twitch. Live scene control (show/hide layers, volumes, templates, wake/sleep the stream) arrives over the **VLX Connector** IPC socket from ChatBridge. The canonical inter-service contracts are specified in **[ARCHITECTURE.md → VLX Stream Flow contracts](ARCHITECTURE.md#vlx-stream-flow-contracts)**.

---

## How it works

VisionBridge is a Cloud-Native "sidecar" compositor built on three pillars:

1. **DOM-dominant rendering** — all media renders in the Chromium DOM across up to **13 Z-layers** (`Z0`–`Z12`).
2. **GStreamer capture core** — a static pipeline (`ximagesrc` on Xvfb `:99` + `pulsesrc`) records the composited canvas.
3. **Local MediaMTX sidecar** — GStreamer muxes and pushes the output unencrypted to a **local** MediaMTX (`rtmp://127.0.0.1:1999/streamout`). All external routing, RTMPS and TLS resilience are delegated to that local MediaMTX via its **static configuration** (destinations + certificate settings), keeping the compositor itself simple and low-latency.

> **Note:** external routing/TLS is configured statically in the bundled MediaMTX template (and, optionally, MediaMTX's own `runOnReady`/`runOnPublish` hooks). VisionBridge does not depend on any other VLX service to reach its destinations.

## Requirements

- **Hardware:** multi-core CPU for GStreamer, adequate RAM for media buffering.
- **Software:** modern Linux (e.g. Debian / Ubuntu), GStreamer 1.0 (good/bad/ugly + libav), Chromium, Xvfb, PulseAudio.
- **Network:** high-bandwidth, low-latency link for SRT/WebRTC ingest and simultaneous output.

```bash
apt-get install gstreamer1.0-tools gstreamer1.0-plugins-base gstreamer1.0-plugins-good \
                gstreamer1.0-plugins-bad gstreamer1.0-plugins-ugly gstreamer1.0-libav
```

## Installation & build

VisionBridge follows the ecosystem **"Build as User, Install as Root"** workflow.

```bash
# 1. Clone and build (as a normal user)
mkdir -p ~/Projects && cd ~/Projects
git clone https://github.com/viruslox/VLX_VisionBridge.git
cd VLX_VisionBridge
./build.sh

# 2. Switch to root (e.g. `su -`) and run deploy directly by full path (no `cd` needed):
/home/<user>/Projects/VLX_VisionBridge/deploy --check
/home/<user>/Projects/VLX_VisionBridge/deploy
```

`./deploy` auto-detects **INSTALL** vs **UPDATE**, checks GStreamer/Xvfb/PulseAudio/Chromium prerequisites, flags audio lingering conflicts and legacy CGI leftovers, stops active VisionBridge services before replacing binaries/configs/systemd units, enforces `loginctl disable-linger` for stable PulseAudio loopback, and restarts/verifies services cleanly.

## Core principles

- **DOM-dominant** — media renders exclusively in the Chromium DOM; GStreamer only records.
- **Headless first** — managed entirely via config files / DB entries.
- **Dynamic reconfiguration** — hot-reload layouts and sources without dropping the output (where technically possible).
- **Resource optimisation** — sources marked `OFF` are excluded from the pipeline entirely.
- **Multi-destination** — single encode pass with multiple `tee` output clones.

## Layer control rules

- **SSOT pattern** — inbound JSON control commands update the YAML settings file directly; the file watcher then broadcasts over WebSocket to the Chromium clients for zero-CPU DOM manipulation.
- **Keep `chromium_source` active** — Z-layers must stay `active: true`; show/hide is done via WebSocket/JS to avoid stream drops. Setting the **output** stream to `Enabled: false` terminates the encoder to halt broadcast.

```yaml
input:
  resolution: "1920x1080"
  chromium_source:
    active: true
    z1_active: true
    z1_path: "/opt/VLX_VisionBridge/media/layer1.mp4"
    z1_volume: 100
    z1_width: 1920
    z1_height: 1080
    z1_x: 0
    z1_y: 0
```

---

## Configuration reference

VisionBridge is configured via a YAML settings file with six primary sections: `database`, `connector`, `output`, `egress`, `input`, and `control_api`.

### `database`
- `dsn` — path to the SQLite database file.

### `connector`
- `ipc_control_in` — enable the inbound IPC control listener (**VisionBridge is the listener**; ChatBridge is the writer).
- `group` — user group owning the control socket.
- `control_socket` — Unix domain socket path (default `/opt/sockets/vlx_control.sock`).

### `output`
- `active` — toggle streaming output.
- `resolution` — final scaled output resolution.
- `fps`, `video_bitrate`, `audio_bitrate`, `audio_sample_rate` — encode parameters (keyframe interval `key-int-max` is computed dynamically as `fps * 2`).
- `video_preset` — GStreamer `x264enc` speed preset (default `veryfast`; options: `ultrafast`, `superfast`, `veryfast`, `faster`, `fast`, `medium`).
- `video_tune` — GStreamer `x264enc` encoding profile (default `zerolatency`):
  - `zerolatency` — minimum latency (~0 ms encoder buffer), lowest compression efficiency.
  - `broadcast` — disables `tune=zerolatency` to enable MB-tree + 20-frame lookahead + 1 s VBV cap while keeping `bframes=0` (`PTS == DTS`, safest with MediaMTX / `ffmpeg -c copy`; ~0.7 s latency).
  - `broadcast-bframes` — OBS-style broadcast profile with `bframes=2`, MB-tree, 20-frame lookahead, and 1 s VBV cap (~0.8 s latency).
- `destinations` — array of output URIs (default `rtmp://127.0.0.1:1999/streamout` → local MediaMTX).

### `egress`
- `mediamtx_api_url` — local MediaMTX egress v3 REST API base URL (default `http://127.0.0.1:9999`).
- `targets` — map of named egress targets (e.g. `twitch`, `youtube`), each defining `enabled`, `path` (e.g. `streamout_twitch`), `always_available_file`, `run_on_ready`, and `run_on_ready_restart`. Live/Offline switching is handled natively via `GET/POST /api/egress`, IPC `set_egress_state`, and the Web GUI — replacing legacy Apache CGI + `sudoers` wrappers.

### `input`
- `bg_color`, `resolution` (master canvas), `framerate`.
- `carousel_delay`, `carousel_shuffle` — directory-playback behaviour.
- `overlay_server_active` / `overlay_server_port` — internal Web/WebSocket server (default `50051`, serving the compositor canvas and `webrtc.html` WHEP player).
- `media_folder_path` — base media directory (`/opt/VLX_VisionBridge/media`).
- `chromium_source` — up to 13 DOM Z-layers (`Z0`–`Z12`), each with `z*_active`, `z*_path`, `z*_volume`, `z*_width`, `z*_height`, `z*_x`, `z*_y`.

### `control_api`
- `enable`, `bind_address`, `port` (default `8770`), `user`, `pass`.

### Frontend (`frontend.settings`)
- `bind_address` / `bind_port` (default `127.0.0.1:8091`) — GUI web server.
- `VB_GUI_USER` / `VB_GUI_PASS` — GUI Basic Auth.
- `backend_address` / `backend_port` / `backend_user` / `backend_pass` — must match the `control_api` block.

---

## Reverse proxy (Apache)

```apache
# ===== VisionBridge GUI  (frontend :<port>) =====
RedirectMatch ^/visionbridge$  /visionbridge/
ProxyPass        /visionbridge/               http://127.0.0.1:<port>/
ProxyPassReverse /visionbridge/               http://127.0.0.1:<port>/
```

## Consuming the FrameFlow feed

Point a Z-layer at the FrameFlow **ingest** MediaMTX WebRTC/WHEP (or iframe) URL for the SBC path (e.g. `cameraman`). VisionBridge treats it like any other DOM layer, so the camera can be shown, hidden, resized, or volume-mixed live via the connector.

## Consuming PathFlow HUD & map overlays

Point dedicated Chromium Z-layers at **VLX PathFlow** (`127.0.0.1:8010`) under its configured `path_prefix`:

- **Telemetry HUD** (speed, altitude, coordinates): `http://127.0.0.1:8010/<path_prefix>/overlay/hud?device=<slug>&speed=1&alt=1&pos=1`
- **Live Map** (single device, team, or all authorized devices): `http://127.0.0.1:8010/<path_prefix>/overlay/map?device=<slug>` (or `?team=<slug>` / `?scope=all`)

When a PathFlow overlay module is disabled, PathFlow serves an empty transparent page with no WebSocket or map engine loaded, keeping Chromium CPU/RAM overhead at zero.

## Automatic "Be Right Back"

Hook MediaMTX `runOnPublish` / `runOnUnpublish` scripts to inject JSON into VisionBridge's control socket, producing an automatic fallback/BRB screen on signal loss.

---

## License

**GNU General Public License v3.0** — see [LICENSE](LICENSE).

---

<sub>VLX VisionBridge is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
