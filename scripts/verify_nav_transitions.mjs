#!/usr/bin/env node
/**
 * Real Chromium (CDP) regression suite for OnePush navigation transitions,
 * history-stack symmetry, and swipe-back handoff.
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
      }
    });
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

async function openTab(cdp, url, { width = 390, height = 844 } = {}) {
  const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
  const page = new PageSession(cdp, sessionId, targetId);
  await page.send("Page.enable");
  await page.send("Runtime.enable");
  await page.send("Emulation.setDeviceMetricsOverride", {
    width,
    height,
    deviceScaleFactor: 2,
    mobile: true
  });
  await page.send("Page.navigate", { url });
  await page.waitFor(`() => document.readyState === "complete"`);
  return page;
}

async function installProbes(page) {
  await page.eval(`(() => {
    if (window.__navProbeInstalled) return;
    window.__navProbeInstalled = true;
    window.__navProbe = { popstate: 0, transitions: [] };
    window.addEventListener("popstate", () => {
      window.__navProbe.popstate += 1;
    }, true);
    document.addEventListener("transitionstart", (e) => {
      const el = e.target;
      if (el && el.classList && el.classList.contains("nav-page")) {
        window.__navProbe.transitions.push({
          id: el.id,
          prop: e.propertyName,
          t: performance.now()
        });
      }
    }, true);
  })()`);
}

async function resetProbes(page) {
  await page.eval(`(() => {
    window.__navProbe.popstate = 0;
    window.__navProbe.transitions = [];
  })()`);
}

async function readProbeSnapshot(page) {
  return page.eval(`(() => {
    const vp = document.getElementById("nav-vp");
    const chat = document.getElementById("page-chat");
    const list = document.getElementById("page-list");
    const txOf = (el) => {
      const m = new DOMMatrixReadOnly(getComputedStyle(el).transform);
      return Math.round(m.m41 * 10) / 10;
    };
    return {
      url: location.pathname + location.search,
      historyLength: history.length,
      historyIdx: history.state?.idx ?? null,
      historyRoute: history.state?.route ?? null,
      vpClasses: vp ? Array.from(vp.classList).sort() : [],
      chatTx: chat ? txOf(chat) : null,
      listTx: list ? txOf(list) : null,
      popstateCount: window.__navProbe?.popstate ?? 0,
      navTransitions: (window.__navProbe?.transitions ?? []).map((x) => x.id + ":" + x.prop),
      chatTransformTransitions: (window.__navProbe?.transitions ?? []).filter((x) => x.id === "page-chat" && x.prop === "transform").length,
      totalNavTransitionStarts: (window.__navProbe?.transitions ?? []).length
    };
  })()`);
}

async function seedMessages(baseUrl, pushToken, items) {
  for (const item of items) {
    const res = await fetch(`${baseUrl}/api/push`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Authorization": `Bearer ${pushToken}`
      },
      body: JSON.stringify(item)
    });
    assert.equal(res.status, 200, `seed push failed: ${res.status}`);
  }
}

async function loginInPage(page, baseUrl) {
  await page.waitFor(`() => document.getElementById("auth-gate")?.classList.contains("open")`);
  await page.eval(`(() => {
    document.getElementById("auth-user-input").value = "admin";
    document.getElementById("auth-pass-input").value = "password";
    document.getElementById("auth-submit-btn").click();
  })()`);
  await page.waitFor(`() => !document.getElementById("auth-gate")?.classList.contains("open") && document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 2`);
}

async function main() {
  const chromePath = findChrome();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "onepush-nav-e2e-"));
  const dataDir = path.join(tmpDir, "data");
  const chromeProfile = path.join(tmpDir, "chrome-profile");
  const binPath = path.join(tmpDir, "onepush-test-bin");
  fs.mkdirSync(dataDir, { recursive: true });
  fs.mkdirSync(chromeProfile, { recursive: true });

  const serverPort = await getFreePort();
  const cdpPort = await getFreePort();
  const baseUrl = `http://127.0.0.1:${serverPort}`;
  const pushToken = "nav-e2e-token-123";

  let serverProc = null;
  let chromeProc = null;
  let cdp = null;

  const cleanup = () => {
    cdp?.close();
    try { chromeProc?.kill("SIGKILL"); } catch {}
    try { serverProc?.kill("SIGKILL"); } catch {}
    try { fs.rmSync(tmpDir, { recursive: true, force: true }); } catch {}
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

    await seedMessages(baseUrl, pushToken, [
      { group: "Alpha", title: "Alpha Notice", body: "Message in Alpha" },
      { group: "Beta", title: "Beta Notice", body: "Message in Beta" }
    ]);

    // 2. Launch real headless Chrome with CDP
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

    // 3. Open OnePush and authenticate
    const page = await openTab(cdp, `${baseUrl}/`);
    await loginInPage(page, baseUrl);
    await page.send("Page.navigate", { url: `${baseUrl}/` });
    await page.waitFor(`() => document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 2`);
    await installProbes(page);
    await sleep(450);

    const results = [];

    // ------------------------------------------------------------------
    // TEST 1: External history.back() (native edge-swipe / trackpad popstate)
    // Must land instantaneously with 0 nav-page transitionstart events across chat, settings & L2
    // ------------------------------------------------------------------
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat")`);
    await sleep(480);

    await resetProbes(page);
    await page.eval(`history.back()`);
    await sleep(500);
    const t1Chat = await readProbeSnapshot(page);
    assert.equal(t1Chat.popstateCount, 1, "T1 chat: expected 1 popstate");
    assert.equal(t1Chat.totalNavTransitionStarts, 0, `T1 chat: external popstate must trigger 0 nav transitions, got ${JSON.stringify(t1Chat.navTransitions)}`);
    assert.equal(t1Chat.url, "/", "T1 chat: expected URL /");
    assert.equal(t1Chat.chatTx, 390, "T1 chat: expected page-chat at translateX(100%) = 390px");
    assert.equal(t1Chat.listTx, 0, "T1 chat: expected page-list at translateX(0)");
    results.push({ name: "T1A external popstate (chat -> list)", ...t1Chat });

    // Settings -> Tokens L2 -> external back -> Settings -> external back -> List
    await page.eval(`document.getElementById("open-settings-btn").click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-settings")`);
    await sleep(460);
    await page.eval(`document.getElementById("open-tokens-btn").click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-tokens")`);
    await sleep(460);

    await resetProbes(page);
    await page.eval(`history.back()`);
    await sleep(480);
    const t1L2 = await readProbeSnapshot(page);
    assert.equal(t1L2.popstateCount, 1, "T1 L2: expected 1 popstate");
    assert.equal(t1L2.totalNavTransitionStarts, 0, `T1 L2: expected 0 transitions, got ${JSON.stringify(t1L2.navTransitions)}`);
    assert.equal(t1L2.url, "/?view=settings", "T1 L2: expected URL /?view=settings");
    results.push({ name: "T1B external popstate (tokens L2 -> settings)", ...t1L2 });

    await resetProbes(page);
    await page.eval(`history.back()`);
    await sleep(480);
    const t1Set = await readProbeSnapshot(page);
    assert.equal(t1Set.popstateCount, 1, "T1 settings: expected 1 popstate");
    assert.equal(t1Set.totalNavTransitionStarts, 0, `T1 settings: expected 0 transitions, got ${JSON.stringify(t1Set.navTransitions)}`);
    assert.equal(t1Set.url, "/", "T1 settings: expected URL /");
    results.push({ name: "T1C external popstate (settings -> list)", ...t1Set });

    // ------------------------------------------------------------------
    // TEST 2: Active button (<) & Esc return -> exactly 1 slide transition, no replay from popstate
    // ------------------------------------------------------------------
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await sleep(480);

    await resetProbes(page);
    await page.eval(`document.getElementById("chat-back-btn").click()`);
    await sleep(520);
    const t2Btn = await readProbeSnapshot(page);
    assert.equal(t2Btn.chatTransformTransitions, 1, `T2 button: expected exactly 1 page-chat transform transition, got ${t2Btn.chatTransformTransitions}`);
    assert.equal(t2Btn.popstateCount, 1, "T2 button: expected 1 symmetric history.back popstate");
    assert.equal(t2Btn.url, "/", "T2 button: expected URL /");
    assert.equal(t2Btn.historyIdx, 0, "T2 button: expected history.state.idx === 0");
    results.push({ name: "T2A back button (<) return", ...t2Btn });

    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await sleep(480);
    await resetProbes(page);
    await page.eval(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
    await sleep(520);
    const t2Esc = await readProbeSnapshot(page);
    assert.equal(t2Esc.chatTransformTransitions, 1, `T2 Esc: expected exactly 1 page-chat transform transition, got ${t2Esc.chatTransformTransitions}`);
    assert.equal(t2Esc.url, "/", "T2 Esc: expected URL /");
    assert.equal(t2Esc.historyIdx, 0, "T2 Esc: expected history.state.idx === 0");
    results.push({ name: "T2B Escape key return", ...t2Esc });

    // ------------------------------------------------------------------
    // TEST 3: History stack symmetry across repeated enter/exit cycles
    // ------------------------------------------------------------------
    const baseHistLen = await page.eval(`history.length`);
    for (const ch of ["Alpha", "Beta", "Alpha", "Beta"]) {
      await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="${ch}"]').click()`);
      await sleep(160);
      await page.eval(`document.getElementById("chat-back-btn").click()`);
      await sleep(160);
    }
    await sleep(420);
    const t3 = await readProbeSnapshot(page);
    assert.equal(t3.url, "/", "T3: expected URL /");
    assert.equal(t3.historyIdx, 0, "T3: expected historyIdx 0");
    assert.ok(t3.historyLength <= baseHistLen + 1, `T3: history.length grew unbounded (${baseHistLen} -> ${t3.historyLength})`);
    results.push({ name: "T3 repeated enter/exit history symmetry", baseHistLen, ...t3 });

    // ------------------------------------------------------------------
    // TEST 4: bindSwipeBack - left-edge deadzone, pointercancel safety, seamless handoff
    // ------------------------------------------------------------------
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await sleep(480);

    // 4A: Touch starting inside left-edge deadzone (x=12 < 28) must NOT engage bindSwipeBack
    const edgeResult = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 12, clientY: 300, pointerId: 11, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 220, clientY: 300, pointerId: 11, pointerType: "touch", bubbles: true }));
      const draggingDuringMove = chat.classList.contains("dragging");
      const inlineTx = chat.style.transform;
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 220, clientY: 300, pointerId: 11, pointerType: "touch", bubbles: true }));
      return { draggingDuringMove, inlineTx, stillOpen: document.getElementById("nav-vp").classList.contains("show-chat") };
    })()`);
    assert.equal(edgeResult.draggingDuringMove, false, "T4A: left-edge touch must not engage bindSwipeBack");
    assert.equal(edgeResult.inlineTx, "", "T4A: left-edge touch must not mutate inline transform");
    assert.equal(edgeResult.stillOpen, true, "T4A: left-edge touch must not close chat via JS swipe");

    // 4B: pointercancel past threshold must abort cleanly, NOT commit close
    const cancelResult = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 80, clientY: 300, pointerId: 12, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 260, clientY: 300, pointerId: 12, pointerType: "touch", bubbles: true }));
      const dragging = chat.classList.contains("dragging");
      chat.dispatchEvent(new PointerEvent("pointercancel", { clientX: 260, clientY: 300, pointerId: 12, pointerType: "touch", bubbles: true }));
      return { dragging, stillOpen: document.getElementById("nav-vp").classList.contains("show-chat") };
    })()`);
    assert.equal(cancelResult.dragging, true, "T4B: non-edge drag should engage dragging");
    assert.equal(cancelResult.stillOpen, true, "T4B: pointercancel must never commit close");
    await sleep(450);

    // 4C: Non-edge swipe past 30% threshold -> seamless handoff from drag position without snapping back to 0
    await resetProbes(page);
    const swipeSamples = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      const txOf = () => Math.round(new DOMMatrixReadOnly(getComputedStyle(chat).transform).m41 * 10) / 10;
      const raf = () => new Promise((r) => requestAnimationFrame(r));
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 80, clientY: 300, pointerId: 13, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 140, clientY: 300, pointerId: 13, pointerType: "touch", bubbles: true }));
      await raf();
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 260, clientY: 300, pointerId: 13, pointerType: "touch", bubbles: true }));
      await raf();
      await raf();
      const beforeUpTx = txOf();
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 260, clientY: 300, pointerId: 13, pointerType: "touch", bubbles: true }));
      const samples = [];
      for (let i = 0; i < 6; i++) {
        await raf();
        samples.push(txOf());
      }
      return { beforeUpTx, samples };
    })()`);
    await sleep(500);
    const t4Swipe = await readProbeSnapshot(page);
    const minSampleTx = Math.min(...swipeSamples.samples);
    assert.equal(swipeSamples.beforeUpTx, 180, `T4C: expected drag offset 180px before pointerup, got ${swipeSamples.beforeUpTx}`);
    assert.ok(minSampleTx >= 175, `T4C: page snapped back toward 0 after pointerup! samples=${JSON.stringify(swipeSamples.samples)}`);
    assert.equal(t4Swipe.chatTransformTransitions, 1, `T4C: expected 1 seamless slide-out transition, got ${t4Swipe.chatTransformTransitions}`);
    assert.equal(t4Swipe.url, "/", "T4C: expected URL /");
    assert.equal(t4Swipe.historyIdx, 0, "T4C: expected historyIdx 0");
    results.push({ name: "T4 swipe-back deadzone + cancel + seamless handoff", edgeResult, cancelResult, swipeSamples, ...t4Swipe });

    // ------------------------------------------------------------------
    // TEST 5: Cold-start deep link (/?channel=Alpha) -> back stays in app, never exits site
    // ------------------------------------------------------------------
    const deepPage = await openTab(cdp, `${baseUrl}/?channel=Alpha`);
    await deepPage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Alpha"`);
    await installProbes(deepPage);
    await sleep(200);
    await resetProbes(deepPage);
    await deepPage.eval(`document.getElementById("chat-back-btn").click()`);
    await sleep(500);
    const t5 = await readProbeSnapshot(deepPage);
    assert.equal(t5.url, "/", "T5 cold-start: expected URL /");
    assert.equal(t5.historyIdx, 0, "T5 cold-start: expected historyIdx 0");
    assert.equal(t5.chatTransformTransitions, 1, "T5 cold-start: expected 1 slide-out transition");
    assert.equal(t5.popstateCount, 0, "T5 cold-start: must use replaceState (0 popstate), not history.back out of site");
    results.push({ name: "T5 cold-start deep link safe return", ...t5 });
    await cdp.send("Target.closeTarget", { targetId: deepPage.targetId });

    // 5B: Cold-start notification deep link (/?msg=m1&channel=Alpha) -> left-edge swipe (x=0) MUST exit to list
    const deepEdgePage = await openTab(cdp, `${baseUrl}/?msg=m1&channel=Alpha`);
    await deepEdgePage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Alpha"`);
    await installProbes(deepEdgePage);
    await sleep(200);
    await resetProbes(deepEdgePage);
    const t5EdgeDrag = await deepEdgePage.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 0, clientY: 320, pointerId: 51, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 180, clientY: 320, pointerId: 51, pointerType: "touch", bubbles: true }));
      const draggingAtEdge0 = chat.classList.contains("dragging");
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 180, clientY: 320, pointerId: 51, pointerType: "touch", bubbles: true }));
      return { draggingAtEdge0 };
    })()`);
    await sleep(500);
    const t5Edge = await readProbeSnapshot(deepEdgePage);
    assert.equal(t5EdgeDrag.draggingAtEdge0, true, "T5B: cold-start deep link must engage swipe-back from x=0 left edge");
    assert.equal(t5Edge.url, "/", "T5B: left-edge swipe on cold-start deep link must exit to /");
    assert.equal(t5Edge.historyIdx, 0, "T5B: expected historyIdx 0");
    assert.equal(t5Edge.popstateCount, 0, "T5B: must stay in app via replaceState (0 popstate)");
    // After returning to list and entering Beta via user tap, left-edge deadzone MUST re-enable for native swipe
    await deepEdgePage.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await deepEdgePage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Beta"`);
    await sleep(450);
    const t5ReArmedDeadzone = await deepEdgePage.eval(`(() => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 12, clientY: 320, pointerId: 52, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 200, clientY: 320, pointerId: 52, pointerType: "touch", bubbles: true }));
      const dragging = chat.classList.contains("dragging");
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 200, clientY: 320, pointerId: 52, pointerType: "touch", bubbles: true }));
      return { dragging, stillOpen: document.getElementById("nav-vp").classList.contains("show-chat") };
    })()`);
    assert.equal(t5ReArmedDeadzone.dragging, false, "T5B: after user tap from list, left-edge deadzone must re-arm");
    assert.equal(t5ReArmedDeadzone.stillOpen, true, "T5B: left-edge touch after user tap must stay reserved for native swipe");
    results.push({ name: "T5B cold-start left-edge swipe exit + deadzone re-arm", t5EdgeDrag, t5ReArmedDeadzone, ...t5Edge });
    await cdp.send("Target.closeTarget", { targetId: deepEdgePage.targetId });
    await page.send("Page.bringToFront");
    await sleep(150);

    // ------------------------------------------------------------------
    // TEST 6: Unread channel rapid return (<400ms, pendingListSync === true)
    // ------------------------------------------------------------------
    await seedMessages(baseUrl, pushToken, [
      { group: "Beta", title: "Fresh Unread", body: "Triggers pendingListSync" }
    ]);
    await sleep(850); // respect syncOnResume 800ms throttle
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => {
      const row = document.querySelector('.tg-chat-row[data-open-chat="Beta"]');
      return Boolean(row && row.querySelector('.tg-unread-badge'));
    }`);
    await sleep(100);
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await sleep(120); // strictly < 400ms while pendingListSync is still true
    await resetProbes(page);
    await page.eval(`document.getElementById("chat-back-btn").click()`);
    await sleep(520);
    const t6 = await readProbeSnapshot(page);
    const betaUnreadStillPresent = await page.eval(`Boolean(document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge'))`);
    assert.equal(betaUnreadStillPresent, false, "T6: unread badge on Beta should be cleared after rapid return");
    assert.equal(t6.chatTransformTransitions, 1, `T6: expected 1 transition on rapid return, got ${t6.chatTransformTransitions}`);
    assert.equal(t6.url, "/", "T6: expected URL /");
    results.push({ name: "T6 unread rapid return (<400ms pendingListSync)", betaUnreadStillPresent, ...t6 });

    // ------------------------------------------------------------------
    // TEST 7: Notification click Cache-Storage wakeup fallback (dropped postMessage)
    // ------------------------------------------------------------------
    await seedMessages(baseUrl, pushToken, [
      { group: "Alpha", title: "Wakeup Ping", body: "Direct to chat via Cache intent" }
    ]);
    await page.eval(`(async () => {
      const cache = await caches.open("onepush-nav-intent-v1");
      await cache.put("/__onepush_pending_nav__", new Response(JSON.stringify({
        clickId: "test-click-1",
        channel: "Alpha",
        id: "",
        ts: Date.now()
      }), { headers: { "Content-Type": "application/json" } }));
    })()`);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Alpha"`);
    await page.waitFor(`() => document.getElementById("chat-canvas").textContent.includes("Direct to chat via Cache intent")`);
    const intentCleared = await page.eval(`(async () => {
      const cache = await caches.open("onepush-nav-intent-v1");
      return !(await cache.match("/__onepush_pending_nav__"));
    })()`);
    assert.equal(intentCleared, true, "T7: pending nav intent cache entry must be cleared after consumption");
    await resetProbes(page);
    const t7EdgeSwipe = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 8, clientY: 320, pointerId: 71, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 200, clientY: 320, pointerId: 71, pointerType: "touch", bubbles: true }));
      const draggingAtEdge = chat.classList.contains("dragging");
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 200, clientY: 320, pointerId: 71, pointerType: "touch", bubbles: true }));
      return { draggingAtEdge };
    })()`);
    await sleep(500);
    const t7 = await readProbeSnapshot(page);
    assert.equal(t7EdgeSwipe.draggingAtEdge, true, "T7: notification Cache-intent direct open must allow left-edge swipe back");
    assert.equal(t7.url, "/", "T7: expected URL / after left-edge swipe from notification chat");
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await sleep(250);
    const stayedOnList = await page.eval(`!document.getElementById("nav-vp").classList.contains("show-chat")`);
    assert.equal(stayedOnList, true, "T7: subsequent focus must not re-open consumed notification chat");
    results.push({ name: "T7 notification Cache-intent wakeup + left-edge swipe + single-shot consume", intentCleared, stayedOnList, t7EdgeSwipe, ...t7 });

    // ------------------------------------------------------------------
    // TEST 8: Notification open-mode setting ("list") syncs to SW cache & lands on list
    // ------------------------------------------------------------------
    await page.eval(`document.getElementById("open-settings-btn").click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-settings")`);
    await page.eval(`document.querySelector('#set-notif-open-seg [data-notif-open="list"]').click()`);
    await sleep(120);
    const swPrefSynced = await page.eval(`(async () => {
      const cache = await caches.open("onepush-nav-intent-v1");
      const res = await cache.match("/__onepush_sw_prefs__");
      if (!res) return null;
      return await res.json();
    })()`);
    assert.equal(swPrefSynced?.notifOpen, "list", `T8: expected SW pref notifOpen=list, got ${JSON.stringify(swPrefSynced)}`);
    await page.eval(`document.getElementById("set-back-btn").click()`);
    await sleep(450);
    // Enter Beta chat, then trigger a list-mode notification intent -> must return to list
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Beta"`);
    await sleep(200);
    await page.eval(`(async () => {
      const cache = await caches.open("onepush-nav-intent-v1");
      await cache.put("/__onepush_pending_nav__", new Response(JSON.stringify({
        clickId: "test-click-list-1",
        mode: "list",
        channel: "",
        id: "",
        ts: Date.now()
      }), { headers: { "Content-Type": "application/json" } }));
    })()`);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => !document.getElementById("nav-vp").classList.contains("show-chat") && window.location.pathname === "/" && !window.location.search`);
    // Cold-start notification URL with msg+channel while pref=list must also stay on list
    const listNotifPage = await openTab(cdp, `${baseUrl}/?msg=m1&channel=Alpha`);
    await listNotifPage.waitFor(`() => document.getElementById("tg-list-scroll").querySelectorAll(".tg-chat-row").length >= 2`);
    await sleep(150);
    const listColdOnList = await listNotifPage.eval(`!document.getElementById("nav-vp").classList.contains("show-chat")`);
    assert.equal(listColdOnList, true, "T8: cold-start notification URL (?msg&channel) with notifOpen=list must stay on list");
    await cdp.send("Target.closeTarget", { targetId: listNotifPage.targetId });
    await page.send("Page.bringToFront");
    results.push({ name: "T8 notification open-mode=list pref sync & list landing", swPrefSynced, listColdOnList, ...(await readProbeSnapshot(page)) });

    // Restore notifOpen="chat" for unread regression tests
    await page.eval(`document.getElementById("open-settings-btn").click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-settings")`);
    await page.eval(`document.querySelector('#set-notif-open-seg [data-notif-open="chat"]').click()`);
    await sleep(120);
    await page.eval(`document.getElementById("set-back-btn").click()`);
    await sleep(450);

    const readUnreadSnapshot = () => page.eval(`(() => {
      const betaBadge = document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge')?.textContent || "";
      const alphaBadge = document.querySelector('.tg-chat-row[data-open-chat="Alpha"] .tg-unread-badge')?.textContent || "";
      const unreadTabCount = document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count')?.textContent || "";
      const allTabCounts = Array.from(document.querySelectorAll('#tg-folder-bar .tg-tab-count')).map((el) => el.textContent);
      return { betaBadge, alphaBadge, unreadTabCount, allTabCounts };
    })()`);

    // ------------------------------------------------------------------
    // TEST 9: First-frame exit (swipe-back mid-drag & 0ms back click) clears row + folder-bar unread
    // ------------------------------------------------------------------
    await seedMessages(baseUrl, pushToken, [
      { group: "Beta", title: "T9 Swipe Unread", body: "Check folder bar & row during mid-drag" }
    ]);
    await sleep(850);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => Boolean(document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge')) && Boolean(document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count'))`);
    await sleep(80);

    // 9A: Enter Beta, wait <400ms, start swipe-back drag (exposes underlying #page-list BEFORE closeChat)
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await sleep(100);
    const t9MidDrag = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 80, clientY: 300, pointerId: 91, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 220, clientY: 300, pointerId: 91, pointerType: "touch", bubbles: true }));
      const betaBadge = document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge')?.textContent || "";
      const unreadTabCount = document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count')?.textContent || "";
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 220, clientY: 300, pointerId: 91, pointerType: "touch", bubbles: true }));
      return { betaBadge, unreadTabCount };
    })()`);
    assert.equal(t9MidDrag.betaBadge, "", `T9A: Beta row unread badge still visible mid-swipe: "${t9MidDrag.betaBadge}"`);
    assert.equal(t9MidDrag.unreadTabCount, "", `T9A: Folder-bar unread count still visible mid-swipe: "${t9MidDrag.unreadTabCount}"`);
    await sleep(480);

    // 9B: Enter Beta, wait <400ms, click back and sample at 0ms synchronously
    await seedMessages(baseUrl, pushToken, [
      { group: "Beta", title: "T9 Click Back", body: "Check 0ms back frame" }
    ]);
    await sleep(850);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => Boolean(document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge')) && Boolean(document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count'))`);
    await sleep(80);
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await sleep(100);
    const t9ZeroMs = await page.eval(`(() => {
      document.getElementById("chat-back-btn").click();
      return {
        betaBadge: document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge')?.textContent || "",
        unreadTabCount: document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count')?.textContent || ""
      };
    })()`);
    assert.equal(t9ZeroMs.betaBadge, "", `T9B: Beta row unread badge still present at 0ms back frame: "${t9ZeroMs.betaBadge}"`);
    assert.equal(t9ZeroMs.unreadTabCount, "", `T9B: Folder-bar unread count still present at 0ms back frame: "${t9ZeroMs.unreadTabCount}"`);
    await sleep(480);
    results.push({ name: "T9 first-frame exit unread clear (mid-swipe & 0ms back)", t9MidDrag, t9ZeroMs, ...(await readProbeSnapshot(page)) });

    // ------------------------------------------------------------------
    // TEST 10: Notification direct-open (no row.onclick timer) -> swipe expose & exit must be 0 unread
    // ------------------------------------------------------------------
    await seedMessages(baseUrl, pushToken, [
      { group: "Alpha", title: "T10 Notif Direct", body: "Direct open via Cache intent" }
    ]);
    await sleep(850);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => Boolean(document.querySelector('.tg-chat-row[data-open-chat="Alpha"] .tg-unread-badge')) && Boolean(document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count'))`);
    await sleep(80);
    await page.eval(`(async () => {
      const cache = await caches.open("onepush-nav-intent-v1");
      await cache.put("/__onepush_pending_nav__", new Response(JSON.stringify({
        clickId: "test-click-t10",
        mode: "chat",
        channel: "Alpha",
        id: "",
        ts: Date.now()
      }), { headers: { "Content-Type": "application/json" } }));
    })()`);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Alpha"`);
    await sleep(120);
    const t10MidDrag = await page.eval(`(async () => {
      const chat = document.getElementById("page-chat");
      chat.dispatchEvent(new PointerEvent("pointerdown", { clientX: 80, clientY: 300, pointerId: 101, pointerType: "touch", bubbles: true }));
      chat.dispatchEvent(new PointerEvent("pointermove", { clientX: 220, clientY: 300, pointerId: 101, pointerType: "touch", bubbles: true }));
      const alphaBadge = document.querySelector('.tg-chat-row[data-open-chat="Alpha"] .tg-unread-badge')?.textContent || "";
      const unreadTabCount = document.querySelector('#tg-folder-bar [data-folder="unread"] .tg-tab-count')?.textContent || "";
      chat.dispatchEvent(new PointerEvent("pointerup", { clientX: 220, clientY: 300, pointerId: 101, pointerType: "touch", bubbles: true }));
      return { alphaBadge, unreadTabCount };
    })()`);
    assert.equal(t10MidDrag.alphaBadge, "", `T10: Alpha row unread badge leaked on notif-open swipe: "${t10MidDrag.alphaBadge}"`);
    assert.equal(t10MidDrag.unreadTabCount, "", `T10: Folder-bar unread count leaked on notif-open swipe: "${t10MidDrag.unreadTabCount}"`);
    await sleep(480);
    results.push({ name: "T10 notif direct-open exit unread clear", t10MidDrag, ...(await readProbeSnapshot(page)) });

    // ------------------------------------------------------------------
    // TEST 11: Stale in-flight GET /api/messages race against markChannelRead must NOT resurrect unread
    // ------------------------------------------------------------------
    await seedMessages(baseUrl, pushToken, [
      { group: "Beta", title: "T11 Stale Race", body: "In-flight GET returns read:false after markChannelRead" }
    ]);
    await sleep(850);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => Boolean(document.querySelector('.tg-chat-row[data-open-chat="Beta"] .tg-unread-badge'))`);
    await sleep(850);

    // Hold the next GET /api/messages response AFTER it has fetched the unread snapshot from server
    await page.eval(`(() => {
      window.__origFetchT11 = window.fetch.bind(window);
      window.__t11Gate = null;
      window.__t11Held = false;
      window.__t11ReadPosted = false;
      let armed = true;
      window.fetch = async (input, init) => {
        const url = typeof input === "string" ? input : input?.url || "";
        const method = (init?.method || "GET").toUpperCase();
        if (armed && method === "GET" && url.includes("/api/messages")) {
          armed = false;
          const res = await window.__origFetchT11(input, init);
          window.__t11Held = true;
          await new Promise((resolve) => { window.__t11Gate = resolve; });
          return res;
        }
        if (method === "POST" && url.includes("/api/channels/read")) {
          const res = await window.__origFetchT11(input, init);
          window.__t11ReadPosted = true;
          return res;
        }
        return window.__origFetchT11(input, init);
      };
      window.__t11Kick = setInterval(() => {
        if (window.__t11Held) {
          clearInterval(window.__t11Kick);
          window.__t11Kick = null;
          return;
        }
        window.dispatchEvent(new Event("focus"));
      }, 250);
      window.dispatchEvent(new Event("focus"));
    })()`);
    await page.waitFor(`() => window.__t11Held === true`);
    await page.eval(`(() => { if (window.__t11Kick) { clearInterval(window.__t11Kick); window.__t11Kick = null; } })()`);

    // Enter Beta while stale GET /api/messages (containing Beta read:false) is still in flight
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Beta"]').click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && window.__t11ReadPosted === true`);

    // Release the stale GET response and verify unread is NOT resurrected
    await page.eval(`(() => { window.__t11Gate?.(); })()`);
    await sleep(120);
    await page.eval(`document.getElementById("chat-back-btn").click()`);
    const t11Immediate = await readUnreadSnapshot();
    await sleep(480);
    const t11Settled = await readUnreadSnapshot();
    await page.eval(`(() => { if (window.__origFetchT11) { window.fetch = window.__origFetchT11; delete window.__origFetchT11; } })()`);
    assert.equal(t11Immediate.betaBadge, "", `T11: stale GET resurrected Beta row badge immediately: "${t11Immediate.betaBadge}"`);
    assert.equal(t11Immediate.unreadTabCount, "", `T11: stale GET resurrected folder-bar unread immediately: "${t11Immediate.unreadTabCount}"`);
    assert.equal(t11Settled.betaBadge, "", `T11: stale GET resurrected Beta row badge after settle: "${t11Settled.betaBadge}"`);
    assert.equal(t11Settled.unreadTabCount, "", `T11: stale GET resurrected folder-bar unread after settle: "${t11Settled.unreadTabCount}"`);
    results.push({ name: "T11 stale GET /api/messages race immunity", t11Immediate, t11Settled, ...(await readProbeSnapshot(page)) });

    // ------------------------------------------------------------------
    // TEST 12: New message arrives while viewing active chat -> auto-marked read, 0 unread on exit & server
    // ------------------------------------------------------------------
    await page.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await page.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat") && document.getElementById("chat-title").textContent === "Alpha"`);
    await sleep(450);

    await seedMessages(baseUrl, pushToken, [
      { group: "Alpha", title: "T12 Live In-Chat", body: "Arrived while user is actively viewing Alpha" }
    ]);
    await sleep(850);
    await page.eval(`window.dispatchEvent(new Event("focus"))`);
    await page.waitFor(`() => document.getElementById("chat-canvas").textContent.includes("Arrived while user is actively viewing Alpha")`);
    await sleep(150);

    await page.eval(`document.getElementById("chat-back-btn").click()`);
    const t12Immediate = await readUnreadSnapshot();
    await sleep(480);
    const t12Settled = await readUnreadSnapshot();
    const t12ServerUnread = await page.eval(`(async () => {
      const res = await fetch("/api/messages", { credentials: "same-origin", cache: "no-store" });
      const data = await res.json();
      return (data.messages || []).filter((m) => ((m.group || "").trim() || "默认频道") === "Alpha" && !m.read).length;
    })()`);
    assert.equal(t12Immediate.alphaBadge, "", `T12: Alpha row badge still present after viewing live message: "${t12Immediate.alphaBadge}"`);
    assert.equal(t12Immediate.unreadTabCount, "", `T12: Folder-bar unread still present after viewing live message: "${t12Immediate.unreadTabCount}"`);
    assert.equal(t12Settled.alphaBadge, "", `T12: Alpha row badge still present after settle: "${t12Settled.alphaBadge}"`);
    assert.equal(t12ServerUnread, 0, `T12: Server still has ${t12ServerUnread} unread message(s) in Alpha after viewing`);
    results.push({ name: "T12 active-chat live incoming message auto-read", t12Immediate, t12Settled, t12ServerUnread, ...(await readProbeSnapshot(page)) });

    // ------------------------------------------------------------------
    // TEST 13: iOS Standalone PWA uses replaceState only (zero pushState/history.back)
    // and handles left-edge swipe (x=8) in JS so iOS 26 native swipe can never land on about:blank
    // ------------------------------------------------------------------
    const iosPage = await openTab(cdp, `${baseUrl}/`);
    await iosPage.send("Emulation.setUserAgentOverride", {
      userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148"
    });
    await iosPage.send("Page.addScriptToEvaluateOnNewDocument", {
      source: `Object.defineProperty(window.navigator, "standalone", { value: true, configurable: true });`
    });
    await iosPage.send("Page.navigate", { url: `${baseUrl}/` });
    await iosPage.waitFor(`() => document.querySelectorAll('.tg-chat-row[data-open-chat]').length >= 2`);
    await installProbes(iosPage);
    await sleep(300);

    await iosPage.eval(`(() => {
      window.__iosHistCounts = { push: 0, back: 0, replace: 0 };
      const origPush = history.pushState.bind(history);
      const origBack = history.back.bind(history);
      const origReplace = history.replaceState.bind(history);
      history.pushState = (...a) => { window.__iosHistCounts.push++; return origPush(...a); };
      history.back = (...a) => { window.__iosHistCounts.back++; return origBack(...a); };
      history.replaceState = (...a) => { window.__iosHistCounts.replace++; return origReplace(...a); };
    })()`);
    const t13BaseHistLen = await iosPage.eval(`history.length`);

    await iosPage.eval(`document.querySelector('.tg-chat-row[data-open-chat="Alpha"]').click()`);
    await iosPage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-chat")`);
    await sleep(450);

    // Swipe right from left edge x=8 (inside 36px zone) -> must be handled by JS swipe-back
    await iosPage.eval(`(() => {
      const p = document.getElementById("page-chat");
      p.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 91, pointerType: "touch", clientX: 8, clientY: 320, button: 0 }));
      p.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerId: 91, pointerType: "touch", clientX: 160, clientY: 322, button: 0 }));
      p.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 91, pointerType: "touch", clientX: 190, clientY: 322, button: 0 }));
    })()`);
    await sleep(450);

    const t13AfterSwipe = await readProbeSnapshot(iosPage);
    const t13CountsAfterChat = await iosPage.eval(`({ ...window.__iosHistCounts, histLen: history.length })`);
    assert.equal(t13AfterSwipe.vpClasses.includes("show-chat"), false, "T13: iOS standalone x=8 edge swipe must exit chat");
    assert.equal(t13AfterSwipe.url, "/", "T13: iOS standalone URL must settle at /");
    assert.equal(t13CountsAfterChat.push, 0, `T13: iOS standalone must never call history.pushState, got ${t13CountsAfterChat.push}`);
    assert.equal(t13CountsAfterChat.back, 0, `T13: iOS standalone must never call history.back, got ${t13CountsAfterChat.back}`);
    assert.equal(t13CountsAfterChat.histLen, t13BaseHistLen, `T13: history.length grew from ${t13BaseHistLen} to ${t13CountsAfterChat.histLen}`);
    assert.ok(t13CountsAfterChat.replace >= 2, `T13: expected replaceState calls on enter/exit, got ${t13CountsAfterChat.replace}`);

    // Settings -> Tokens -> Back button also stays replaceState-only
    await iosPage.eval(`document.getElementById("open-settings-btn").click()`);
    await iosPage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-settings")`);
    await sleep(300);
    await iosPage.eval(`document.getElementById("open-tokens-btn").click()`);
    await iosPage.waitFor(`() => document.getElementById("nav-vp").classList.contains("show-tokens")`);
    await sleep(300);
    await iosPage.eval(`document.getElementById("tok-back-btn").click()`);
    await sleep(350);
    await iosPage.eval(`document.getElementById("set-back-btn").click()`);
    await sleep(350);
    const t13FinalCounts = await iosPage.eval(`({ ...window.__iosHistCounts, histLen: history.length })`);
    const t13FinalSnap = await readProbeSnapshot(iosPage);
    assert.equal(t13FinalCounts.push, 0, "T13: settings/tokens navigation must not call pushState in iOS standalone");
    assert.equal(t13FinalCounts.back, 0, "T13: settings/tokens back must not call history.back in iOS standalone");
    assert.equal(t13FinalCounts.histLen, t13BaseHistLen, "T13: history.length must stay constant across all routes");
    assert.equal(t13FinalSnap.url, "/", "T13: final URL must be /");
    results.push({ name: "T13 iOS standalone replaceState-only & x=8 left-edge swipe", baseHistLen: t13BaseHistLen, historyLength: t13FinalCounts.histLen, ...t13FinalSnap });

    console.log(`ALL ${results.length} REAL CHROMIUM NAVIGATION TESTS PASSED:`);
    for (const r of results) {
      console.log(`- [PASS] ${r.name}:`, JSON.stringify({
        url: r.url,
        historyIdx: r.historyIdx,
        popstateCount: r.popstateCount,
        totalNavTransitionStarts: r.totalNavTransitionStarts,
        chatTransformTransitions: r.chatTransformTransitions,
        ...(r.swipeSamples ? { swipeSamples: r.swipeSamples } : {}),
        ...(r.baseHistLen !== undefined ? { baseHistLen: r.baseHistLen, historyLength: r.historyLength } : {}),
        ...(r.betaUnreadStillPresent !== undefined ? { betaUnreadStillPresent: r.betaUnreadStillPresent } : {})
      }));
    }
  } finally {
    cleanup();
  }
}

main().catch((err) => {
  console.error("NAV VERIFICATION FAILED:", err);
  process.exit(1);
});
