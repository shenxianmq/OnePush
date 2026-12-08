#!/usr/bin/env node
/**
 * Real Chromium (CDP) regression suite for OnePush session-list visual stability:
 *   1. No-op polling & foreground resume cause 0 DOM mutations, 0 icon/manifest rewrites, 0 redundant network fetches.
 *   2. Single-channel push updates only the changed row while preserving DOM & avatar <img> instances of unchanged channels (and changed channel's avatar <img>).
 *   3. Active swipe-open tray on a channel row survives background sync intact.
 *   4. Chat room header avatar survives no-op polling without DOM destruction.
 *   5. Cold start (no-folder hidden bar, whitepup localStorage icon, cached boot + focus/pageshow) produces CLS === 0, zero wrong-icon flash, and no duplicate boot /api/messages burst.
 *
 * Zero external npm dependencies (uses Node 22 built-in fetch + WebSocket + local Chrome).
 */
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, "..");

const CHROME_CANDIDATES = [
  process.env.CHROME_PATH,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/Applications/Chromium.app/Contents/MacOS/Chromium",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium"
].filter(Boolean);

// Minimal valid 1x1 PNG (blue / red) for real avatar image tests
const PNG_BLUE = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkWPjfDwAEfQHzbpFsPDAAAAAElFTkSuQmCC",
  "base64"
);
const PNG_RED = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
  "base64"
);

function findChrome() {
  for (const p of CHROME_CANDIDATES) {
    if (fs.existsSync(p)) return p;
  }
  throw new Error(`No Chrome/Chromium binary found. Checked: ${CHROME_CANDIDATES.join(", ")}`);
}

async function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, "127.0.0.1", () => {
      const { port } = srv.address();
      srv.close(() => resolve(port));
    });
    srv.on("error", reject);
  });
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function waitForHttp(url, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url);
      if (res.ok) return res;
      lastErr = new Error(`HTTP ${res.status}`);
    } catch (e) {
      lastErr = e;
    }
    await sleep(100);
  }
  throw new Error(`Timed out waiting for ${url}: ${lastErr?.message || lastErr}`);
}

class CDPClient {
  constructor(wsUrl) {
    this.wsUrl = wsUrl;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
  }

  async connect() {
    this.ws = new WebSocket(this.wsUrl);
    await new Promise((resolve, reject) => {
      this.ws.addEventListener("open", resolve, { once: true });
      this.ws.addEventListener("error", reject, { once: true });
    });
    this.ws.addEventListener("message", (ev) => {
      const msg = JSON.parse(ev.data);
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        if (msg.error) reject(new Error(`CDP ${msg.error.code}: ${msg.error.message}`));
        else resolve(msg.result);
      } else if (msg.method) {
        const key = `${msg.sessionId || ""}:${msg.method}`;
        const set = this.listeners.get(key);
        if (set) {
          for (const fn of set) fn(msg.params);
        }
      }
    });
  }

  on(sessionId, method, fn) {
    const key = `${sessionId || ""}:${method}`;
    if (!this.listeners.has(key)) this.listeners.set(key, new Set());
    this.listeners.get(key).add(fn);
    return () => this.listeners.get(key)?.delete(fn);
  }

  send(method, params = {}, sessionId = undefined) {
    const id = this.nextId++;
    const payload = { id, method, params };
    if (sessionId) payload.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify(payload));
    });
  }

  close() {
    try { this.ws?.close(); } catch {}
  }
}

class PageSession {
  constructor(cdp, sessionId, targetId) {
    this.cdp = cdp;
    this.sessionId = sessionId;
    this.targetId = targetId;
  }

  send(method, params = {}) {
    return this.cdp.send(method, params, this.sessionId);
  }

  on(method, fn) {
    return this.cdp.on(this.sessionId, method, fn);
  }

  async eval(expression) {
    const res = await this.send("Runtime.evaluate", {
      expression,
      awaitPromise: true,
      returnByValue: true
    });
    if (res.exceptionDetails) {
      const text = res.exceptionDetails.exception?.description || res.exceptionDetails.text;
      throw new Error(`Page eval failed: ${text}`);
    }
    return res.result?.value;
  }

  async waitFor(fnExpr, timeoutMs = 8000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const ok = await this.eval(`Boolean((${fnExpr})())`);
      if (ok) return;
      await sleep(50);
    }
    throw new Error(`waitFor timed out: ${fnExpr}`);
  }
}

async function openTab(cdp, url, { width = 390, height = 844, preloadScript = "" } = {}) {
  const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
  const page = new PageSession(cdp, sessionId, targetId);
  await page.send("Page.enable");
  await page.send("Runtime.enable");
  await page.send("Network.enable");
  await page.send("Emulation.setDeviceMetricsOverride", {
    width,
    height,
    deviceScaleFactor: 2,
    mobile: true
  });
  if (preloadScript) {
    await page.send("Page.addScriptToEvaluateOnNewDocument", { source: preloadScript });
  }
  await page.send("Page.navigate", { url });
  await page.waitFor(`() => document.readyState === "complete"`);
  return page;
}

async function apiPush(baseUrl, pushToken, item) {
  const res = await fetch(`${baseUrl}/api/push`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "Authorization": `Bearer ${pushToken}`
    },
    body: JSON.stringify(item)
  });
  assert.equal(res.status, 200, `push failed: ${res.status}`);
}

async function apiChannelConfig(baseUrl, pushToken, body) {
  const res = await fetch(`${baseUrl}/api/channels/config`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "Authorization": `Bearer ${pushToken}`
    },
    body: JSON.stringify(body)
  });
  assert.equal(res.status, 200, `channel config failed: ${res.status}`);
}

async function loginInPage(page) {
  await page.waitFor(`() => document.getElementById("auth-gate")?.classList.contains("open")`);
  await page.eval(`(() => {
    document.getElementById("auth-user-input").value = "admin";
    document.getElementById("auth-pass-input").value = "password";
    document.getElementById("auth-submit-btn").click();
  })()`);
  await page.waitFor(`() => !document.getElementById("auth-gate")?.classList.contains("open") && document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 3`);
}

async function main() {
  const chromePath = findChrome();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "onepush-stability-e2e-"));
  const dataDir = path.join(tmpDir, "data");
  const mediaDir = path.join(dataDir, "media");
  const chromeProfile = path.join(tmpDir, "chrome-profile");
  const binPath = path.join(tmpDir, "onepush-test-bin");
  fs.mkdirSync(mediaDir, { recursive: true });
  fs.mkdirSync(chromeProfile, { recursive: true });

  fs.writeFileSync(path.join(mediaDir, "avatar_alpha.png"), PNG_BLUE);
  fs.writeFileSync(path.join(mediaDir, "avatar_beta.png"), PNG_RED);

  const serverPort = await getFreePort();
  const cdpPort = await getFreePort();
  const baseUrl = `http://127.0.0.1:${serverPort}`;
  const pushToken = "stability-e2e-token-123";

  let serverProc = null;
  let chromeProc = null;
  let cdp = null;

  const cleanup = () => {
    cdp?.close();
    try { chromeProc?.kill("SIGKILL"); } catch {}
    try { serverProc?.kill("SIGKILL"); } catch {}
    try { fs.rmSync(tmpDir, { recursive: true, force: true }); } catch {}
  };

  const failures = [];
  const record = (name, ok, detail) => {
    const icon = ok ? "PASS" : "FAIL";
    console.log(`[${icon}] ${name}: ${JSON.stringify(detail)}`);
    if (!ok) failures.push({ name, detail });
  };

  try {
    // 1. Build & launch isolated OnePush server
    await new Promise((resolve, reject) => {
      const b = spawn("go", ["build", "-o", binPath, "."], { cwd: REPO_ROOT, stdio: "inherit" });
      b.on("exit", (code) => (code === 0 ? resolve() : reject(new Error(`go build failed: ${code}`))));
    });

    serverProc = spawn(binPath, [], {
      cwd: REPO_ROOT,
      env: {
        ...process.env,
        LISTEN_ADDR: `127.0.0.1:${serverPort}`,
        DATA_DIR: dataDir,
        PUSH_TOKEN: pushToken
      },
      stdio: ["ignore", "pipe", "pipe"]
    });
    await waitForHttp(`${baseUrl}/healthz`);

    await apiPush(baseUrl, pushToken, { group: "Alpha", title: "Alpha 1", body: "Initial alpha body" });
    await sleep(20);
    await apiPush(baseUrl, pushToken, { group: "Beta", title: "Beta 1", body: "Initial beta body" });
    await sleep(20);
    await apiPush(baseUrl, pushToken, { group: "Gamma", title: "Gamma 1", body: "Initial gamma body" });
    await apiChannelConfig(baseUrl, pushToken, { channel: "Alpha", avatar_url: "/media/avatar_alpha.png", folder: "Ops" });
    await apiChannelConfig(baseUrl, pushToken, { channel: "Beta", avatar_url: "/media/avatar_beta.png", folder: "Ops" });

    // 2. Launch real headless Chrome
    chromeProc = spawn(chromePath, [
      "--headless=new",
      "--disable-gpu",
      "--no-first-run",
      "--no-default-browser-check",
      `--user-data-dir=${chromeProfile}`,
      `--remote-debugging-port=${cdpPort}`,
      "about:blank"
    ], { stdio: ["ignore", "pipe", "pipe"] });

    const verRes = await waitForHttp(`http://127.0.0.1:${cdpPort}/json/version`);
    const ver = await verRes.json();
    cdp = new CDPClient(ver.webSocketDebuggerUrl);
    await cdp.connect();

    // 3. Authenticate & settle on list view
    const page = await openTab(cdp, `${baseUrl}/`);
    await loginInPage(page);
    await sleep(400);

    // ------------------------------------------------------------------
    // S1: No-op polling & foreground resume -> 0 DOM mutations, 0 resource rewrites/refetches
    // ------------------------------------------------------------------
    const s1Requests = [];
    const offNet1 = page.on("Network.requestWillBeSent", (params) => {
      const u = new URL(params.request.url);
      s1Requests.push(u.pathname + u.search);
    });

    await page.eval(`(() => {
      window.__s1 = {
        listChildList: 0,
        listAttrs: 0,
        folderChildList: 0,
        folderAttrs: 0,
        headIconAttrs: 0,
        brandImgAttrs: 0,
        rows: {},
        imgs: {}
      };
      document.querySelectorAll('.tg-chat-row[data-open-chat]').forEach((row) => {
        const id = row.dataset.openChat;
        window.__s1.rows[id] = row;
        window.__s1.imgs[id] = row.querySelector('.av img');
      });
      const observe = (el, opts, bucket) => {
        if (!el) return;
        const mo = new MutationObserver((records) => {
          for (const r of records) {
            if (r.type === "childList") window.__s1[bucket + "ChildList"] += 1;
            else window.__s1[bucket + "Attrs"] += 1;
          }
        });
        mo.observe(el, opts);
        (window.__s1Observers ||= []).push(mo);
      };
      observe(document.getElementById("tg-list-scroll"), { childList: true, subtree: true, attributes: true, characterData: true }, "list");
      observe(document.getElementById("tg-folder-bar"), { childList: true, subtree: true, attributes: true, characterData: true }, "folder");
      const headMo = new MutationObserver((records) => {
        window.__s1.headIconAttrs += records.length;
      });
      ["link-favicon", "link-apple-icon", "link-manifest"].forEach((id) => {
        const el = document.getElementById(id);
        if (el) headMo.observe(el, { attributes: true, attributeFilter: ["href"] });
      });
      window.__s1Observers.push(headMo);
      const brandMo = new MutationObserver((records) => {
        window.__s1.brandImgAttrs += records.length;
      });
      const brandImg = document.getElementById("brand-mini-img");
      if (brandImg) brandMo.observe(brandImg, { attributes: true, attributeFilter: ["src"] });
      window.__s1Observers.push(brandMo);
    })()`);

    // Trigger 2 real no-op foreground-resume syncs spaced past 800ms throttle
    await sleep(900);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await sleep(1000);
    await page.eval(`document.dispatchEvent(new Event("visibilitychange"))`);
    await sleep(700);

    const s1 = await page.eval(`(() => {
      (window.__s1Observers || []).forEach((mo) => mo.disconnect());
      const sameRows = {};
      const sameImgs = {};
      for (const id of Object.keys(window.__s1.rows)) {
        const row = document.querySelector('.tg-chat-row[data-open-chat="' + id + '"]');
        sameRows[id] = row === window.__s1.rows[id];
        if (window.__s1.imgs[id]) {
          sameImgs[id] = row?.querySelector('.av img') === window.__s1.imgs[id];
        }
      }
      return {
        listChildList: window.__s1.listChildList,
        listAttrs: window.__s1.listAttrs,
        folderChildList: window.__s1.folderChildList,
        folderAttrs: window.__s1.folderAttrs,
        headIconAttrs: window.__s1.headIconAttrs,
        brandImgAttrs: window.__s1.brandImgAttrs,
        sameRows,
        sameImgs
      };
    })()`);
    offNet1();

    const s1ApiCalls = s1Requests.filter((p) => p.startsWith("/api/messages")).length;
    const s1RedundantAssets = s1Requests.filter((p) => p.startsWith("/manifest.json") || p.startsWith("/media/") || p.startsWith("/icon-"));
    const s1Ok =
      s1ApiCalls >= 2 &&
      s1.listChildList === 0 &&
      s1.listAttrs === 0 &&
      s1.folderChildList === 0 &&
      s1.folderAttrs === 0 &&
      s1.headIconAttrs === 0 &&
      s1.brandImgAttrs === 0 &&
      s1RedundantAssets.length === 0 &&
      Object.values(s1.sameRows).every(Boolean) &&
      Object.values(s1.sameImgs).every(Boolean);
    record("S1 no-op sync stability", s1Ok, { s1ApiCalls, s1RedundantAssets, ...s1 });

    // ------------------------------------------------------------------
    // S2: Push 1 message to Alpha -> unchanged rows & ALL avatar <img> keep same instance
    // ------------------------------------------------------------------
    await page.eval(`(() => {
      window.__s2 = { rows: {}, imgs: {}, shells: {} };
      document.querySelectorAll('.tg-chat-row[data-open-chat]').forEach((row) => {
        const id = row.dataset.openChat;
        window.__s2.rows[id] = row;
        window.__s2.shells[id] = row.closest('.tg-row-shell');
        window.__s2.imgs[id] = row.querySelector('.av img');
      });
    })()`);

    await apiPush(baseUrl, pushToken, { group: "Alpha", title: "Alpha 2", body: "Incremental update payload" });
    await sleep(900);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => {
      const row = document.querySelector('.tg-chat-row[data-open-chat="Alpha"]');
      return row && row.textContent.includes("Incremental update payload");
    }`);

    const s2 = await page.eval(`(() => {
      const out = { sameShells: {}, sameRows: {}, sameImgs: {}, alphaUnread: "", avatarLazyCount: 0 };
      for (const id of Object.keys(window.__s2.rows)) {
        const row = document.querySelector('.tg-chat-row[data-open-chat="' + id + '"]');
        out.sameRows[id] = row === window.__s2.rows[id];
        out.sameShells[id] = row?.closest('.tg-row-shell') === window.__s2.shells[id];
        if (window.__s2.imgs[id]) {
          out.sameImgs[id] = row?.querySelector('.av img') === window.__s2.imgs[id];
        }
      }
      out.alphaUnread = document.querySelector('.tg-chat-row[data-open-chat="Alpha"] .tg-unread-badge')?.textContent || "";
      out.avatarLazyCount = document.querySelectorAll('#tg-list-scroll .av img[loading="lazy"]').length;
      return out;
    })()`);

    const s2Ok =
      s2.sameRows.Beta === true &&
      s2.sameRows.Gamma === true &&
      s2.sameRows.Alpha === true &&
      s2.sameImgs.Alpha === true &&
      s2.sameImgs.Beta === true &&
      s2.alphaUnread === "2" &&
      s2.avatarLazyCount === 0;
    record("S2 keyed incremental update", s2Ok, s2);

    // ------------------------------------------------------------------
    // S3: Open swipe tray on Beta -> background sync with new Alpha push preserves swipe state
    // ------------------------------------------------------------------
    await page.eval(`(() => {
      const row = document.querySelector('.tg-chat-row[data-open-chat="Beta"]');
      window.__s3BetaRow = row;
      const rect = row.getBoundingClientRect();
      const y = rect.top + rect.height / 2;
      row.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, clientX: 300, clientY: y, pointerId: 11, button: 0 }));
      row.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 120, clientY: y, pointerId: 11, button: 0 }));
      row.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, clientX: 120, clientY: y, pointerId: 11, button: 0 }));
    })()`);
    await sleep(150);

    await apiPush(baseUrl, pushToken, { group: "Alpha", title: "Alpha 3", body: "While beta swiped open" });
    await sleep(900);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => {
      const row = document.querySelector('.tg-chat-row[data-open-chat="Alpha"]');
      return row && row.textContent.includes("While beta swiped open");
    }`);

    const s3 = await page.eval(`(() => {
      const row = document.querySelector('.tg-chat-row[data-open-chat="Beta"]');
      const tx = row ? row.style.transform : "";
      const m = /translateX\\((-?\\d+(?:\\.\\d+)?)px\\)/.exec(tx || "");
      return {
        sameBetaRow: row === window.__s3BetaRow,
        betaTransform: tx,
        betaOffsetPx: m ? parseFloat(m[1]) : 0
      };
    })()`);
    const s3Ok = s3.sameBetaRow === true && s3.betaOffsetPx <= -150;
    record("S3 swipe-open tray preserved during sync", s3Ok, s3);

    // Close swipe before opening chat
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await sleep(120);

    // ------------------------------------------------------------------
    // S4: Chat room header avatar survives no-op sync without DOM destruction
    // ------------------------------------------------------------------
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat")`);
    await sleep(500);

    await page.eval(`(() => {
      window.__s4 = { mutations: 0, img: document.querySelector('#chat-head-av img') };
      window.__s4Mo = new MutationObserver((records) => { window.__s4.mutations += records.length; });
      window.__s4Mo.observe(document.getElementById("chat-head-av"), { childList: true, subtree: true, attributes: true });
    })()`);
    await sleep(900);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await sleep(600);
    const s4 = await page.eval(`(() => {
      window.__s4Mo.disconnect();
      return {
        mutations: window.__s4.mutations,
        sameImg: document.querySelector('#chat-head-av img') === window.__s4.img
      };
    })()`);
    const s4Ok = s4.mutations === 0 && s4.sameImg === true;
    record("S4 chat header avatar stability", s4Ok, s4);

    // ------------------------------------------------------------------
    // S5: Cold-start scenarios (no-folder hidden bar, whitepup icon, cached boot + focus burst)
    // ------------------------------------------------------------------
    // Remove folders so folder-bar should stay hidden on cold start
    await apiChannelConfig(baseUrl, pushToken, { channel: "Alpha", folder: "" });
    await apiChannelConfig(baseUrl, pushToken, { channel: "Beta", folder: "" });
    // Mark all read so unread folder tab is also absent -> folder-bar hidden
    const authToken = await page.eval(`localStorage.getItem("one_session_token") || sessionStorage.getItem("one_session_token") || ""`);
    await fetch(`${baseUrl}/api/channels/read`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Session-Token": authToken },
      body: JSON.stringify({ channel: "" })
    });
    // Also delete custom folder "Ops" via session
    await fetch(`${baseUrl}/api/folders/Ops`, {
      method: "DELETE",
      headers: { "X-Session-Token": authToken }
    });
    // Refresh once to update localStorage cache with no-folder, all-read state & select whitepup icon
    await page.eval(`(() => {
      const p = JSON.parse(localStorage.getItem("one_prefs_v3") || "{}");
      p.appIcon = "whitepup";
      p.folder = "all";
      localStorage.setItem("one_prefs_v3", JSON.stringify(p));
    })()`);
    await page.send("Page.navigate", { url: `${baseUrl}/` });
    await page.waitFor(`() => document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 3`);
    await sleep(500);

    // Now open a fresh tab with earliest-possible preload probes (inherits same origin localStorage & cookies)
    const preloadProbe = `(() => {
      window.__cold = { cls: 0, shifts: [], brandSrcHistory: [] };
      try {
        new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            if (!entry.hadRecentInput) {
              window.__cold.cls += entry.value;
              window.__cold.shifts.push({ value: Number(entry.value.toFixed(5)), t: Math.round(entry.startTime) });
            }
          }
        }).observe({ type: "layout-shift", buffered: true });
      } catch {}
      const recordBrand = (el) => {
        if (!el) return;
        const s = el.getAttribute("src") || "";
        if (!s) return;
        const h = window.__cold.brandSrcHistory;
        if (!h.length || h[h.length - 1] !== s) h.push(s);
      };
      const attachBrand = () => {
        const el = document.getElementById("brand-mini-img");
        if (el && !el.__watched) {
          el.__watched = true;
          recordBrand(el);
          new MutationObserver(() => recordBrand(el)).observe(el, { attributes: true, attributeFilter: ["src"] });
        }
      };
      const docMo = new MutationObserver(() => attachBrand());
      docMo.observe(document, { childList: true, subtree: true });
      document.addEventListener("DOMContentLoaded", () => {
        attachBrand();
        recordBrand(document.getElementById("brand-mini-img"));
      });
    })();`;

    const coldPage = await openTab(cdp, `${baseUrl}/`, { preloadScript: preloadProbe });
    const coldNet = [];
    coldPage.on("Network.requestWillBeSent", (params) => {
      const u = new URL(params.request.url);
      coldNet.push(u.pathname + u.search);
    });
    // Navigate again so Network listener captures the whole cold load from request 0
    await coldPage.send("Page.navigate", { url: `${baseUrl}/` });
    await coldPage.waitFor(`() => document.readyState === "complete" && document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 3`);
    // Immediately simulate browser focus + pageshow right after load (classic "刚点进来" double-sync)
    await coldPage.eval(`(() => {
      window.dispatchEvent(new Event("focus"));
      window.dispatchEvent(new Event("pageshow"));
    })()`);
    await sleep(600);

    const s5 = await coldPage.eval(`(() => ({
      cls: Number(window.__cold.cls.toFixed(5)),
      shifts: window.__cold.shifts,
      brandSrcHistory: window.__cold.brandSrcHistory,
      authLogoSrc: document.getElementById("auth-logo-img")?.getAttribute("src") || "",
      folderBarDisplay: getComputedStyle(document.getElementById("tg-folder-bar")).display
    }))()`);

    const coldApiMessagesCount = coldNet.filter((p) => p.startsWith("/api/messages")).length;
    const hadWrongBrandSrc = s5.brandSrcHistory.some((s) => s.includes("fatpup"));
    const brandCorrectOnce = s5.brandSrcHistory.length === 1 && s5.brandSrcHistory[0].includes("whitepup");
    const authLogoCorrect = s5.authLogoSrc.includes("whitepup");
    const s5Ok =
      s5.cls === 0 &&
      brandCorrectOnce &&
      authLogoCorrect &&
      !hadWrongBrandSrc &&
      s5.folderBarDisplay === "none" &&
      coldApiMessagesCount === 1;
    record("S5 cold-start zero CLS / zero wrong-icon / no duplicate boot fetch", s5Ok, {
      ...s5,
      coldApiMessagesCount
    });

    if (failures.length > 0) {
      console.error(`\nFAILED ${failures.length} check(s).`);
      process.exitCode = 1;
    } else {
      console.log("\nALL STABILITY CHECKS PASSED.");
    }
  } finally {
    cleanup();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
