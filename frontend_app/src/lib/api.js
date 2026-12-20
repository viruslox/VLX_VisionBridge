// Relative URLs so the SPA works behind an Apache subpath in front of the
// frontend server (Vite base "./").

export async function getStatus() {
  const r = await fetch("api/status");
  if (!r.ok) throw new Error("status request failed: " + r.status);
  return r.json();
}

export function toggleOutput(enabled) {
  return post("api/output", { enabled });
}

export function setOutputEncoding(videoTune, videoPreset) {
  return post("api/output/encoding", { video_tune: videoTune, video_preset: videoPreset });
}

export function toggleEgress(target, enabled) {
  return post("api/egress", { target, enabled });
}

export function reloadChromium() {
  return post("api/chromium/reload", {});
}

export function toggleLayer(index, enabled, path) {
  const body = { index, enabled };
  if (path !== undefined && path !== null) body.path = path;
  return post("api/layer", body);
}

export function setLayerGeometry(index, x, y, width, height) {
  return post("api/layer/geometry", { index, x, y, width, height });
}

export function setVolume(index, volume) {
  return post("api/volume", { index, volume });
}

export async function listMedia() {
  const r = await fetch("api/media");
  if (!r.ok) return { media_folder_path: "/opt/VLX_VisionBridge/media", items: [] };
  return r.json();
}

export function shutdown() {
  return post("api/shutdown", {});
}

export async function listTemplates() {
  const r = await fetch("api/templates");
  if (!r.ok) throw new Error("templates list failed: " + r.status);
  return (await r.json()).templates || [];
}

export function saveTemplate(name) {
  return post("api/templates/save", { name });
}
export function saveTemplateToFile(name) {
  return post("api/templates/save-file", { name });
}
export function importTemplateFromFile(name) {
  return post("api/templates/import-file", { name });
}
export function applyTemplate(name) {
  return post("api/templates/apply", { name });
}
export function deleteTemplate(name) {
  return post("api/templates/delete", { name });
}

async function post(url, body) {
  const r = await fetch(url, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!r.ok) {
    let msg = "request failed: " + r.status;
    try {
      const e = await r.json();
      if (e && e.error) msg = e.error;
    } catch (_) {
      /* ignore */
    }
    throw new Error(msg);
  }
  return r.json();
}
