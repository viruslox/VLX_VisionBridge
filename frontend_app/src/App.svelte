<script>
  import { onMount, onDestroy } from "svelte";
  import { getStatus, toggleOutput, setOutputEncoding, toggleEgress, reloadChromium, toggleLayer, setLayerGeometry, setVolume, listMedia, shutdown } from "./lib/api.js";
  import Templates from "./lib/Templates.svelte";
  import SystemStatus from "./lib/SystemStatus.svelte";

  let status = $state({
    output: { active: false, resolution: "", fps: 0, video_preset: "veryfast", video_tune: "zerolatency" },
    chromium: { active: false },
    overlay_server_active: false,
    media_folder_path: "/opt/VLX_VisionBridge/media",
    resolution: "",
    framerate: 0,
    layers: [],
    egress_targets: [],
    system_usage: { cpu: 0, ram: 0, swap: 0 },
  });
  let mediaItems = $state([]);
  let error = $state("");
  let busy = $state(false);
  let tab = $state("control"); // "control" | "templates"
  let poll;

  // local edit buffers so typing a path / dragging volume / editing geometry doesn't fight the poll
  let pathEdit = $state({});
  let openGeomLayer = $state(null);
  let geomEdit = $state({ x: "", y: "", width: "", height: "" });
  let encodingEdit = $state({ tune: null, preset: null });
  let encodingDirty = $derived(
    (encodingEdit.tune !== null && encodingEdit.tune !== (status.output.video_tune || "zerolatency")) ||
    (encodingEdit.preset !== null && encodingEdit.preset !== (status.output.video_preset || "veryfast"))
  );

  async function refresh() {
    try {
      status = await getStatus();
      error = "";
    } catch (e) {
      error = e.message || String(e);
    }
  }

  async function loadMedia() {
    try {
      const m = await listMedia();
      mediaItems = m.items || [];
    } catch (_) {
      mediaItems = [];
    }
  }

  onMount(() => {
    refresh();
    loadMedia();
    poll = setInterval(refresh, 3000);
  });
  onDestroy(() => clearInterval(poll));

  async function onOutput() {
    busy = true;
    try {
      await toggleOutput(!status.output.active);
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onApplyEncoding() {
    const tune = encodingEdit.tune ?? (status.output.video_tune || "zerolatency");
    const preset = encodingEdit.preset ?? (status.output.video_preset || "veryfast");
    busy = true;
    try {
      const res = await setOutputEncoding(tune, preset);
      status.output.video_tune = res.video_tune || tune;
      status.output.video_preset = res.video_preset || preset;
      encodingEdit = { tune: null, preset: null };
      error = "";
      setTimeout(refresh, 500);
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onEgressToggle(target) {
    busy = true;
    try {
      await toggleEgress(target.name, !target.enabled);
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onReloadChromium() {
    busy = true;
    try {
      await reloadChromium();
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onLayerToggle(layer) {
    busy = true;
    try {
      await toggleLayer(layer.index, !layer.active);
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onLayerPath(layer) {
    const path = pathEdit[layer.index];
    if (path === undefined) return;
    busy = true;
    try {
      await toggleLayer(layer.index, layer.active, path);
      delete pathEdit[layer.index];
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onQuickWebRTC(layer) {
    const streamName = prompt("Enter MediaMTX stream path name (e.g. cameraman_01):", "cameraman_01");
    if (!streamName || !streamName.trim()) return;
    const baseDir = status.media_folder_path || "/opt/VLX_VisionBridge/media";
    const fullUrl = `${baseDir.replace(/\/$/, "")}/webrtc.html?stream=${encodeURIComponent(streamName.trim())}`;
    busy = true;
    try {
      await toggleLayer(layer.index, layer.active, fullUrl);
      delete pathEdit[layer.index];
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  function toggleGeomEditor(layer) {
    if (openGeomLayer === layer.index) {
      openGeomLayer = null;
      return;
    }
    openGeomLayer = layer.index;
    geomEdit = {
      x: layer.x !== null && layer.x !== undefined ? String(layer.x) : "",
      y: layer.y !== null && layer.y !== undefined ? String(layer.y) : "",
      width: layer.width !== null && layer.width !== undefined ? String(layer.width) : "",
      height: layer.height !== null && layer.height !== undefined ? String(layer.height) : "",
    };
  }

  function parseOptionalInt(str) {
    const s = String(str ?? "").trim();
    if (s === "") return null;
    const n = parseInt(s, 10);
    return isNaN(n) ? null : n;
  }

  async function onApplyGeometry(layerIndex) {
    busy = true;
    try {
      await setLayerGeometry(
        layerIndex,
        parseOptionalInt(geomEdit.x),
        parseOptionalInt(geomEdit.y),
        parseOptionalInt(geomEdit.width),
        parseOptionalInt(geomEdit.height)
      );
      openGeomLayer = null;
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  async function onResetFullscreen(layerIndex) {
    busy = true;
    try {
      await setLayerGeometry(layerIndex, null, null, null, null);
      openGeomLayer = null;
      await refresh();
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }

  function formatGeomBadge(layer) {
    const hasSize = layer.width != null || layer.height != null;
    const hasPos = layer.x != null || layer.y != null;
    if (!hasSize && !hasPos) return "Fullscreen";
    const w = layer.width != null ? layer.width : "100%";
    const h = layer.height != null ? layer.height : "100%";
    const x = layer.x != null ? layer.x : 0;
    const y = layer.y != null ? layer.y : 0;
    return `${w}×${h} @ ${x},${y}`;
  }

  let volEdit = $state({});

  function onVolumeInput(layer, value) {
    const vol = Number(value);
    volEdit = { ...volEdit, [layer.index]: vol };
    layer.volume = vol;
  }

  async function onVolumeCommit(layer, value) {
    const vol = Number(value);
    layer.volume = vol;
    try {
      await setVolume(layer.index, vol);
    } catch (e) {
      error = e.message || String(e);
    } finally {
      const next = { ...volEdit };
      delete next[layer.index];
      volEdit = next;
    }
  }

  async function onShutdown() {
    if (!confirm("Restart the VisionBridge service now?")) return;
    busy = true;
    try {
      await shutdown();
      error = "";
    } catch (e) {
      error = e.message || String(e);
    }
    busy = false;
  }
</script>

<main>
  <h1>VLX VisionBridge</h1>

  <nav class="tabs">
    <button class:sel={tab === "control"} onclick={() => (tab = "control")}>Control</button>
    <button class:sel={tab === "templates"} onclick={() => (tab = "templates")}>Templates</button>
  </nav>

  {#if error}
    <div class="banner err">{error}</div>
  {/if}

  {#if tab === "control"}
    <SystemStatus usage={status.system_usage} />

    <section class="card">
      <h2>Output</h2>
      <div class="row">
        <span class="dot" class:on={status.output.active}></span>
        <span class="name">Stream</span>
        <span class="meta">{status.output.resolution} @ {status.output.fps}fps</span>
        <button class="toggle" class:active={status.output.active} disabled={busy} onclick={onOutput}>
          {status.output.active ? "ON" : "OFF"}
        </button>
      </div>
      <div class="row encoding-row">
        <span class="dot" class:on={(status.output.video_tune || "zerolatency") !== "zerolatency"}></span>
        <span class="name">Encoding (x264)</span>
        <div class="encoding-controls">
          <select
            aria-label="x264 encoding profile"
            disabled={busy}
            value={encodingEdit.tune ?? (status.output.video_tune || "zerolatency")}
            onchange={(e) => (encodingEdit = { ...encodingEdit, tune: e.target.value })}
            title="Encoding profile (zerolatency = min lag; broadcast = MB-tree + lookahead, bframes=0; broadcast-bframes = OBS-like bframes=2)"
          >
            <option value="zerolatency">Zero-Latency (low lag)</option>
            <option value="broadcast">Broadcast (MB-tree, no B-frames)</option>
            <option value="broadcast-bframes">Broadcast + B-frames (OBS-like)</option>
          </select>
          <select
            aria-label="x264 speed preset"
            disabled={busy}
            value={encodingEdit.preset ?? (status.output.video_preset || "veryfast")}
            onchange={(e) => (encodingEdit = { ...encodingEdit, preset: e.target.value })}
            title="x264 speed-preset (slower = sharper video, higher CPU)"
          >
            <option value="ultrafast">ultrafast</option>
            <option value="superfast">superfast</option>
            <option value="veryfast">veryfast</option>
            <option value="faster">faster</option>
            <option value="fast">fast</option>
            <option value="medium">medium</option>
          </select>
        </div>
        <button
          class="toggle"
          class:active={encodingDirty}
          disabled={busy || !encodingDirty}
          onclick={onApplyEncoding}
          title="Save encoding profile and warm-restart GStreamer (~1s) without restarting Chromium"
        >
          Apply
        </button>
      </div>
      <div class="row">
        <span class="dot" class:on={status.chromium.active}></span>
        <span class="name">Chromium compositor</span>
        <span class="meta">
          canvas {status.resolution} @ {status.framerate}fps · overlay server {status.overlay_server_active ? "up" : "down"}
        </span>
        <button class="toggle" disabled={busy} onclick={onReloadChromium} title="Restart the headless Chromium DOM compositor without dropping GStreamer output">
          Reload Chromium
        </button>
      </div>
      {#if status.egress_targets && status.egress_targets.length > 0}
        {#each status.egress_targets as target (target.name)}
          <div class="row">
            <span class="dot" class:on={target.enabled}></span>
            <span class="name">Egress: {target.name}</span>
            <span class="meta">path {target.path}{target.configured ? "" : " (no run_on_ready)"}</span>
            <button class="toggle" class:active={target.enabled} disabled={busy} onclick={() => onEgressToggle(target)}>
              {target.enabled ? "LIVE" : "OFFLINE"}
            </button>
          </div>
        {/each}
      {/if}
    </section>

    <section class="card">
      <h2>Z-Layers</h2>
      <datalist id="vb-media-list">
        {#each mediaItems as item}
          <option value={item}></option>
        {/each}
      </datalist>
      <div class="layers">
        {#each status.layers as layer (layer.index)}
          <div class="layer-block">
            <div class="layer">
              <button
                class="toggle mini"
                class:active={layer.active}
                disabled={busy}
                onclick={() => onLayerToggle(layer)}
                title={layer.active ? "active" : "inactive"}
              >
                Z{layer.index}
              </button>
              <input
                class="path"
                type="text"
                list="vb-media-list"
                value={pathEdit[layer.index] ?? layer.path}
                oninput={(e) => (pathEdit[layer.index] = e.target.value)}
                onblur={() => onLayerPath(layer)}
                onkeydown={(e) => e.key === "Enter" && onLayerPath(layer)}
                placeholder="path / url / folder"
              />
              <button
                class="helper-btn"
                disabled={busy}
                onclick={() => onQuickWebRTC(layer)}
                title="Quick-fill WebRTC WHEP stream path (webrtc.html?stream=...)"
              >
                WebRTC
              </button>
              <button
                class="geom-btn"
                class:sel={openGeomLayer === layer.index}
                disabled={busy}
                onclick={() => toggleGeomEditor(layer)}
                title="Configure layer position (X, Y) and size (Width, Height)"
              >
                {formatGeomBadge(layer)}
              </button>
              <input
                class="vol"
                type="range"
                min="0"
                max="100"
                value={volEdit[layer.index] ?? layer.volume}
                oninput={(e) => onVolumeInput(layer, e.target.value)}
                onchange={(e) => onVolumeCommit(layer, e.target.value)}
              />
              <span class="volval">{volEdit[layer.index] ?? layer.volume}</span>
            </div>
            {#if openGeomLayer === layer.index}
              <div class="geom-editor">
                <label>X <input type="number" placeholder="0" bind:value={geomEdit.x} /></label>
                <label>Y <input type="number" placeholder="0" bind:value={geomEdit.y} /></label>
                <label>W <input type="number" placeholder="100%" bind:value={geomEdit.width} /></label>
                <label>H <input type="number" placeholder="100%" bind:value={geomEdit.height} /></label>
                <button class="toggle active" disabled={busy} onclick={() => onApplyGeometry(layer.index)}>Apply</button>
                <button disabled={busy} onclick={() => onResetFullscreen(layer.index)}>Fullscreen</button>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    </section>



    <section class="card danger">
      <h2>Service</h2>
      <button class="danger-btn" onclick={onShutdown} disabled={busy}>
        Shutdown (systemd relaunches)
      </button>
    </section>
  {:else}
    <section class="card">
      <h2>Layout Templates</h2>
      <Templates />
    </section>
  {/if}
</main>

<style>
  main {
    max-width: 1000px;
    margin: 0 auto;
    padding: 2rem 1rem;
  }
  h1 {
    text-align: center;
    font-size: 2rem;
  }
  h2 {
    font-size: 1.1rem;
    margin: 0 0 0.75rem;
  }
  .tabs {
    display: flex;
    gap: 0.5rem;
    justify-content: center;
    margin-bottom: 1rem;
  }
  .tabs .sel {
    border-color: #646cff;
    color: #646cff;
  }
  .banner {
    padding: 0.6rem 0.9rem;
    border-radius: 8px;
    margin-bottom: 1rem;
  }
  .banner.err {
    background: rgba(255, 107, 107, 0.15);
    color: #ff8787;
  }
  .card {
    border: 1px solid rgba(128, 128, 128, 0.25);
    border-radius: 10px;
    padding: 1rem 1.25rem;
    margin-bottom: 1rem;
  }
  .card.danger {
    border-color: rgba(255, 107, 107, 0.4);
  }
  .row {
    display: grid;
    grid-template-columns: auto 1fr auto auto;
    align-items: center;
    gap: 0.75rem;
    padding: 0.35rem 0;
    border-bottom: 1px solid rgba(128, 128, 128, 0.12);
  }
  .dot {
    width: 10px;
    height: 10px;
    border-radius: 50%;
    background: #888;
  }
  .dot.on {
    background: #37b24d;
  }
  .name {
    font-weight: 500;
  }
  .meta {
    font-size: 0.8rem;
    opacity: 0.65;
  }
  .encoding-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.45rem;
  }
  .encoding-controls select {
    padding: 0.3rem 0.5rem;
    border-radius: 6px;
    border: 1px solid rgba(128, 128, 128, 0.35);
    font-size: 0.82rem;
    font-family: inherit;
    cursor: pointer;
  }
  .toggle.active {
    border-color: #37b24d;
    color: #37b24d;
  }
  .toggle.mini {
    min-width: 44px;
  }
  .layers {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
  }
  .layer-block {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
  }
  .layer {
    display: grid;
    grid-template-columns: auto 1fr auto auto 140px auto;
    align-items: center;
    gap: 0.5rem;
  }
  .helper-btn,
  .geom-btn {
    font-size: 0.75rem;
    padding: 0.3rem 0.55rem;
    white-space: nowrap;
  }
  .geom-btn.sel {
    border-color: #646cff;
    color: #646cff;
  }
  .geom-editor {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.6rem;
    padding: 0.45rem 0.65rem;
    margin-left: 52px;
    border-radius: 8px;
    background: rgba(128, 128, 128, 0.1);
    border: 1px solid rgba(128, 128, 128, 0.25);
    font-size: 0.8rem;
  }
  .geom-editor label {
    display: flex;
    align-items: center;
    gap: 0.3rem;
  }
  .geom-editor input {
    width: 72px;
    padding: 0.25rem 0.4rem;
    border-radius: 5px;
    border: 1px solid rgba(128, 128, 128, 0.35);
    background: transparent;
    color: inherit;
    font-size: 0.8rem;
  }
  .path {
    padding: 0.3rem 0.5rem;
    border-radius: 6px;
    border: 1px solid rgba(128, 128, 128, 0.35);
    background: transparent;
    color: inherit;
    font-size: 0.85rem;
  }
  .vol {
    width: 160px;
  }
  .volval {
    font-size: 0.8rem;
    opacity: 0.7;
    min-width: 28px;
    text-align: right;
  }
  .danger-btn {
    border-color: rgba(255, 107, 107, 0.5);
    color: #ff8787;
  }
</style>
