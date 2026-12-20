# Architecture — VLX VisionBridge

> **Part of the VLX Stream Flow ecosystem — Composition tier.**
> This document details VisionBridge's internal design and its contracts with the sibling services **VLX FrameFlow**, **VLX PathFlow**, and **VLX ChatBridge**.

VLX VisionBridge is a headless, high-performance Go service — a remote, headless OBS Studio for VMs. It uses a **DOM-dominant architecture**: all media rendering happens in the Chromium DOM, while GStreamer is a passive screen recorder (`ximagesrc` on Xvfb `:99` + `pulsesrc`) that pushes the composited output to a local MediaMTX.

---

## The VLX Stream Flow ecosystem

VLX Stream Flow is a self-hosted, end-to-end broadcasting stack composed of four cooperating services:

| Project | Tier | Responsibility | |
| :--- | :--- | :--- | :--- |
| **[VLX FrameFlow](https://github.com/viruslox/VLX_FrameFlow)** | Edge & Transport | Bonded uplink (MLVPN + MPTCP), RK3588 SBC multi-camera SRT encode, local `gpsd` + OsmAnd telemetry sender, VPS relay | |
| **[VLX PathFlow](https://github.com/viruslox/VLX_PathFlow)** | Geospatial & Telemetry | OsmAnd/Traccar HTTP ingest, fleet & external trackers, teams, server-side exclusion zones, private ops map, modular HUD & map overlays | |
| **VLX VisionBridge** | Composition | Headless Chromium-DOM scene compositor + GStreamer capture → MediaMTX restream | **← this repository** |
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

### Reference topology

The reference deployment is a **single VPS** that co-hosts the FrameFlow Server, PathFlow, ChatBridge, and VisionBridge (each with its MediaMTX role), reachable from the SBC over the MLVPN tunnel (`10.1.<10+slot>.x`). Components may be split across hosts; the contracts below are host-agnostic.

---

## VLX Stream Flow contracts

> These five contracts are **normative for the whole ecosystem** and are reproduced verbatim in each project's `ARCHITECTURE.md`. Change them in lockstep across all four repositories.

### Canonical port & endpoint map

| Service | Component | Bind (default) | Purpose |
| :--- | :--- | :--- | :--- |
| FrameFlow | Client API (Gin) | `9090` | `/api/<module>/…` on the SBC |
| FrameFlow | Server relay | `127.0.0.1:9090` | `/api/v1/relay/*`, `/api/v1/peer/:id/*` |
| FrameFlow | Frontend (Svelte) | `127.0.0.1:8080` (Server) · `8080` (SBC) | Control panel + telemetry WS `/ws` |
| FrameFlow | MediaMTX ingest | SRT `8890` · RTMP `1935` · RTMPS `1936` · WebRTC `8889` · API `127.0.0.1:9997` | `cameraman` / `wificam` paths |
| FrameFlow | gpsd | `1198` | local SBC GPS daemon |
| PathFlow | Ingest & Overlay Server | `8010` | OsmAnd/Traccar HTTP ingest, WS `/ws`, `/overlay/hud`, `/overlay/map` |
| PathFlow | Control API | `127.0.0.1:8780` | management REST (Basic Auth) |
| PathFlow | Frontend (Svelte) | `127.0.0.1:8092` | Private ops map & admin GUI → Control API |
| ChatBridge | Server (chat/alert overlays) | `127.0.0.1:8000` | alerts, chat, emotes, scenes overlays |
| ChatBridge | Control API | `127.0.0.1:8760` | management REST |
| ChatBridge | Frontend (Svelte) | `127.0.0.1:8090` | GUI → control API |
| ChatBridge | Connector | `/opt/sockets/vlx_control.sock` | IPC **writer** → VisionBridge |
| VisionBridge | Control API | `127.0.0.1:8770` | management REST |
| VisionBridge | Frontend (Svelte) | `127.0.0.1:8091` | GUI → control API |
| VisionBridge | Overlay/WS server | `50051` | Chromium DOM sync + `webrtc.html` WHEP player |
| VisionBridge | Connector | `/opt/sockets/vlx_control.sock` | IPC **listener** ← ChatBridge |
| VisionBridge | MediaMTX egress | RTMP `127.0.0.1:1999` · RTMPS `1937` · SRT `8891` · API `127.0.0.1:9999` | `streamout` restream |

> ⚠️ **Co-location deconfliction:** on the single-VPS reference topology the FrameFlow ingest MediaMTX (`1936` / `8890`) and the VisionBridge egress MediaMTX (`1937` / `8891`) use distinct default RTMPS and SRT ports, and all four services use non-overlapping HTTP/API/GUI ports (`8000`/`8010`, `8760`/`8770`/`8780`, `8080`/`8090`/`8091`/`8092`).

### 1. Connector (IPC) contract — ChatBridge → VisionBridge

Transport: **newline-delimited JSON over a Unix domain socket** (`/opt/sockets/vlx_control.sock`, `0770`, group `frameflow`). ChatBridge is the writer (`connector.ipc_control_out`); VisionBridge is the listener (`connector.ipc_control_in`).

Envelope:

```json
{ "event_id": "uuid", "timestamp": 1700000000, "action": "…", "target": "…", "payload": { "enabled": true, "text": "…" } }
```

| `action` | `target` | `payload` | Effect on VisionBridge |
| :--- | :--- | :--- | :--- |
| `set_input_state` | `stream` | `{enabled}` | Enable/disable output; disabling SIGKILLs GStreamer. |
| `set_input_state` | `overlay@layerN` | `{enabled, text=path}` | Toggle Z-layer *N*; set its path when enabling (if `text` is non-empty). |
| `set_input_state` | `volume@layerN` | `{text="0..100"}` | Set Z-layer *N* volume (live, no restart). |
| `set_egress_state` | `<target>` (e.g. `twitch`) | `{enabled}` | Switch MediaMTX egress path Live/Offline via v3 REST API (`127.0.0.1:9999`) and persist to `visionbridge.settings`. |
| `reload` | `chromium` | `{}` | Restart the Chromium DOM engine. |
| `apply_template` | — | `{text=template_filename}` | Apply a stored Z-layout template. |

### 2. Command / webhook contract — ChatBridge → FrameFlow

ChatBridge reaches the SBC through the FrameFlow **Server relay**, never the SBC API directly:

```text
POST http://127.0.0.1:9090/api/v1/relay/<path>      →  MLVPN  →  SBC /api/<path>
POST http://127.0.0.1:9090/api/v1/peer/<id>/<path>  →  MLVPN  →  peer SBC /api/<path>
```

Valid `<path>` verbs (Client API): `frameflow/client/{start,stop,status,reset}`, `frameflow/ap/{start,stop,status}`, `frameflow/bonding/{start,stop,status}`, `cameraman/{start,stop,status,list-dev}`, `mediamtx/{start,stop,status}`, `gps/{start,stop,status}`. Example: `POST /api/v1/relay/cameraman/start` with `{"device":"V1A1"}` (1-based video/audio index; `V0A1` is audio-only with placeholder video).

### 3. GPS telemetry contract — FrameFlow & External Trackers → PathFlow

The SBC GPS sender reads local `gpsd` (`TPV` reports on port `1198`) and pushes standard **OsmAnd / Traccar HTTP** telemetry (default every `GPS_INTERVAL_SEC=5` s) to `gps_target_url` (typically `http://10.1.10.1:8010/api/v1/ingest/osmand` over MLVPN):

```text
POST http://10.1.10.1:8010/api/v1/ingest/osmand?id=backpack-01&lat=45.464200&lon=9.190000&altitude=120.50&speed=12.300&speed_unit=ms&bearing=84.20&accuracy=5.20&timestamp=2026-12-10T12:00:00Z
```

- `id` is `GPS_DEVICE_ID` (matching the fleet peer slug in `peers.yaml`; defaults to the SBC hostname).
- Optional `GPS_TOKEN` is sent via `X-PathFlow-Token`; on trusted MLVPN CIDRs (`10.1.0.0/16`), PathFlow authenticates registered FrameFlow fleet units directly.
- PathFlow enforces per-device server-side exclusion zones before storing history or broadcasting to overlays.

### 4. Media-path contract — FrameFlow → VisionBridge

SBC cameras → FrameFlow Client FFmpeg **SRT (bonded, MLVPN)** → FrameFlow Server **MediaMTX** (`cameraman`/`wificam`, SRT `8890`, zero-drop `/offline` fallback) → VisionBridge consumes the feed as a **Chromium Z-layer** (a WebRTC/WHEP or iframe URL pointing at the ingest MediaMTX) → VisionBridge composites and restreams onward.

### 5. Geospatial overlay & control contract — PathFlow ↔ VisionBridge / ChatBridge

- **PathFlow → VisionBridge:** VisionBridge loads PathFlow's independently toggleable Telemetry HUD (`/overlay/hud`) and Live Map (`/overlay/map`) as Chromium Z-layers on `127.0.0.1:8010` under the secret `path_prefix`.
- **ChatBridge → PathFlow:** ChatBridge can trigger stealth mode or toggle PathFlow overlay modules via authenticated HTTP webhooks to `http://127.0.0.1:8780/api/…`.

---

## Project structure

- `internal/models` — core structs (`Layer`, `Config`, `DatabaseConfig`).
- `configs` — `visionbridge.settings.template` embedded via `configs/assets.go` for self-contained installs.
- `internal/config` — YAML parsing, config watching, and diffing.
- `internal/db` — SQLite connection pool (`github.com/mattn/go-sqlite3`) + logging.
- `internal/engine` — GStreamer pipeline generator and process manager, decoupled into `source` (input parsing / path sanitisation), `mixer` (pipeline construction), and `streamer` (multi-destination output). The connector listener lives here (`internal/engine/connector.go`).
- `internal/controlapi` — always-on management REST.
- `internal/ui` — embedded Svelte SPA served by the frontend binary.

## Configuration & hot-reloading

The service is fully configured via `visionbridge.settings` (default `/opt/VLX_VisionBridge/etc/visionbridge.settings`; overridable by `CONFIG_PATH` or a positional argument). A `Config Watcher` (`fsnotify`) monitors the file, and a diffing step selects the action:

- **RequiresFilterUpdate** — Z-layer property changes (`z0..z12` `active`, `path`, `x`, `y`, `width`, `height`, `volume`, and `input.bg_color`) follow the SSOT pattern (YAML write → watcher → WebSocket broadcast) for zero-CPU DOM manipulation without restarting GStreamer.
- **RequiresRestart** — structural changes (`output.resolution`, `output.fps`, `output.video_bitrate`, `output.audio_bitrate`, `output.video_preset`, `output.destinations`, `input.resolution`, `input.framerate`, `chromium_source.active`) terminate the active `gst-launch-1.0` process so the supervisor loop immediately respawns it with the new encoding parameters.

## Input pipeline — HTML overlays (`chromium_source`)

A Chromium process runs non-headless inside an Xvfb display and renders up to **13 Z-layers** (`Z0`–`Z12`):

- All media renders in the DOM; VisionBridge generates `<video autoplay loop>`, `<img>`, or `<iframe>` tags based on the path's inferred content type.
- Directory-based playback resolves media files via `ProcessManager.ResolvePath` and pushes the playlist (`type: "playlist"`) over the WebSocket `sync` payload so Chromium sequences and loops media as a carousel without GStreamer involvement.
- `BgColor` (from `InputSettings`) is injected into the generated HTML; absolute positioning is applied via inline CSS to eliminate browser offsets.

## VLX Connector (IPC integration)

VisionBridge listens on the Unix control socket for inbound `ControlCommand` messages (see the [Connector contract](#1-connector-ipc-contract--chatbridge--visionbridge)). Incoming commands follow the SSOT pattern; `set_input_state`/`volume@layer`/`apply_template`/`reload` are handled by `handleControlCommand`. For performance-sensitive filter generation, `strings.Builder` and stack buffers are preferred over `fmt.Sprintf`.

## Engine, mixer & output

GStreamer captures the Xvfb canvas (`ximagesrc` + `pulsesrc`). The base canvas is `cfg.Input.Resolution`; the final scaled output is `cfg.Output.Resolution` (changes to input resolution require a restart; layer position/size changes may not). The output layer encodes to H.264/AAC and pushes to the **local egress MediaMTX** at `rtmp://127.0.0.1:1999/streamout`. A `tee` muxer clones simultaneous outputs, and automatic codec enforcement prevents conversion failures when mixing media types or dummy streams.

**External routing & TLS** are delegated to the local MediaMTX via its **static configuration** (`destinations` + RTMPS certificate settings), optionally combined with MediaMTX's own `runOnReady`/`runOnPublish` hooks. VisionBridge itself makes no outbound control calls to other VLX services.

## Resilience & process management

A `ProcessManager` governs the GStreamer subprocess:

- **Idle behaviour** — when output is deactivated (config or IPC), GStreamer stays fully dormant (0% CPU) until a `set_input_state` / `target=stream` / `enabled=true` command wakes it.
- **Health monitor** — tracks CPU/RAM and stream stability, logging metrics to SQLite.
- **Error diagnostics** — a 4096-byte `tailBuffer` of stderr classifies failures as `[input]`, `[mixer]`, or `[output]`.
- **RetryTracker** — backoff (5 quick, 2 slow, then dynamic disablement) to isolate failing sources.
- Process reaping and signal listeners prevent zombies after graceful or ungraceful shutdown.

## Persistence & logging

SQLite (default `/opt/VLX_VisionBridge/var/visionbridge.db`) stores reusable source templates, layout presets, and broadcast logs (uptime, bitrate fluctuations, error states).

## Control API & Web GUI

The `ControlAPI` is always-on and independent of the hot-swappable engine: Basic-Auth REST (`bind_address`, `port` default `8770`) exposing status, output toggle, Z-layer path/volume/geometry (`X,Y,W,H`), Chromium hot-reload (`POST /api/chromium/reload`), media folder discovery (`GET /api/media`), and bidirectional SQLite ↔ `.yaml` disk template management. The optional `frontend` binary embeds a Svelte 5 SPA and reverse-proxies to the control API (`frontend.settings`, GUI on `8091`).

## Security

- Non-root execution is enforced (except during installation).
- `SanitizeInputPath` prevents argument injection (paths starting with `-` are prefixed with `./`).
- Strict integer typing for overlay properties (Width, Height, X, Y) prevents filter injection.

---

<sub>VLX VisionBridge is part of the **VLX Stream Flow** ecosystem · [FrameFlow](https://github.com/viruslox/VLX_FrameFlow) · [PathFlow](https://github.com/viruslox/VLX_PathFlow) · [VisionBridge](https://github.com/viruslox/VLX_VisionBridge) · [ChatBridge](https://github.com/viruslox/VLX_ChatBridge)</sub>
