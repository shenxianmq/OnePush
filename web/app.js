(() => {
  const android = window.OneAndroid;
  const SESSION_KEY = "one_session_token";
  const CACHE_KEY = "one_cache_v3";
  const PREFS_KEY = "one_prefs_v3";

  // 5 curated non-green dual-theme palettes (crisp high-contrast Light & Dark)
  const PALETTES = [
    { id: "azure",    name: "天蓝", light: "#007aff", dark: "#0a84ff", onDark: "#ffffff", lightTint: "rgba(0,122,255,0.10)",  darkTint: "rgba(10,132,255,0.18)" },
    { id: "indigo",   name: "靛蓝", light: "#5258e0", dark: "#7c82ff", onDark: "#ffffff", lightTint: "rgba(82,88,224,0.10)",  darkTint: "rgba(124,130,255,0.18)" },
    { id: "coral",    name: "珊瑚", light: "#e5482b", dark: "#ff6b4a", onDark: "#ffffff", lightTint: "rgba(229,72,43,0.10)",  darkTint: "rgba(255,107,74,0.18)" },
    { id: "amber",    name: "琥珀", light: "#d98a1c", dark: "#f5a638", onDark: "#141416", lightTint: "rgba(217,138,28,0.12)", darkTint: "rgba(245,166,56,0.18)" },
    { id: "wisteria", name: "紫藤", light: "#8559e6", dark: "#af8cff", onDark: "#ffffff", lightTint: "rgba(133,89,230,0.10)", darkTint: "rgba(175,140,255,0.18)" }
  ];

  // 7 non-green, zero-Slate gradients synced 1:1 with Go avatar.go (0..5 auto-assigned, 6 neutral charcoal manual-only)
  const AVATAR_GRADS = [
    { id: 0, name: "晴空蓝", css: "linear-gradient(180deg,#52B8FF,#007AFF)" },
    { id: 1, name: "冷靛蓝", css: "linear-gradient(180deg,#8B91FF,#5258E0)" },
    { id: 2, name: "暖珊瑚", css: "linear-gradient(180deg,#FF8A6B,#E04A28)" },
    { id: 3, name: "琥珀金", css: "linear-gradient(180deg,#F7BD64,#C87A16)" },
    { id: 4, name: "紫藤雾", css: "linear-gradient(180deg,#B894FF,#7B52E0)" },
    { id: 5, name: "玫瑰绯", css: "linear-gradient(180deg,#FF85A8,#D83D6C)" },
    { id: 6, name: "中性炭", css: "linear-gradient(180deg,#636366,#3A3A3C)" }
  ];

  const DEFAULT_PREFS = {
    theme: "dark",      // system | dark | light
    paletteId: "azure",
    clampLong: false,
    notifOpen: "chat",  // chat | list
    appIcon: "fatpup",  // fatpup | whitepup
    folder: "all"
  };

  const urlParams = new URLSearchParams(window.location.search);

  function loadPrefs() {
    try {
      const raw = JSON.parse(localStorage.getItem(PREFS_KEY) || "{}");
      const merged = {
        theme: ["system", "dark", "light"].includes(raw.theme) ? raw.theme : DEFAULT_PREFS.theme,
        paletteId: PALETTES.some((p) => p.id === raw.paletteId) ? raw.paletteId : DEFAULT_PREFS.paletteId,
        clampLong: !!raw.clampLong,
        notifOpen: raw.notifOpen === "list" ? "list" : "chat",
        appIcon: ["fatpup", "whitepup"].includes(raw.appIcon) ? raw.appIcon : DEFAULT_PREFS.appIcon,
        folder: typeof raw.folder === "string" && raw.folder.trim() ? raw.folder.trim() : "all"
      };
      const qIcon = (urlParams.get("icon") || "").toLowerCase();
      if (qIcon === "whitepup" || qIcon === "fatpup") merged.appIcon = qIcon;
      return merged;
    } catch {
      return { ...DEFAULT_PREFS };
    }
  }

  function loadCache() {
    try {
      const raw = JSON.parse(localStorage.getItem(CACHE_KEY) || "{}");
      return {
        messages: Array.isArray(raw.messages) ? raw.messages : [],
        mutedChannels: raw.mutedChannels && typeof raw.mutedChannels === "object" ? raw.mutedChannels : {},
        channelMeta: raw.channelMeta && typeof raw.channelMeta === "object" ? raw.channelMeta : {},
        folders: Array.isArray(raw.folders) ? raw.folders : []
      };
    } catch {
      return { messages: [], mutedChannels: {}, channelMeta: {}, folders: [] };
    }
  }

  function loadStoredSession() {
    try {
      return localStorage.getItem(SESSION_KEY) || sessionStorage.getItem(SESSION_KEY) || "";
    } catch {
      return "";
    }
  }

  function saveStoredSession(tok, persist) {
    try {
      localStorage.removeItem(SESSION_KEY);
      sessionStorage.removeItem(SESSION_KEY);
      if (!tok) return;
      if (persist === "session") sessionStorage.setItem(SESSION_KEY, tok);
      else localStorage.setItem(SESSION_KEY, tok);
    } catch {}
  }

  const cached = loadCache();
  const initialPrefs = loadPrefs();
  const initialView = urlParams.get("view") || "";
  const rawInitialChannel = urlParams.get("channel") || "";
  const initialChannel = (urlParams.has("msg") && initialPrefs.notifOpen === "list") ? "" : rawInitialChannel;
  const initialRoute = initialChannel
    ? "chat"
    : (["settings", "tokens", "creds", "folders"].includes(initialView) ? initialView : "list");
  const state = {
    authReady: false,
    sessionToken: loadStoredSession(),
    username: "admin",
    loginPersist: "permanent",
    pushTokens: [],
    pushTokensLoaded: false,
    vapidPublicKey: "",
    subscriptionsCount: 0,
    currentSubscription: null,
    swReg: null,
    messages: cached.messages,
    mutedChannels: cached.mutedChannels,
    channelMeta: cached.channelMeta,
    folders: cached.folders,
    prefs: initialPrefs,
    hasLoadedRemote: false,
    searchQuery: "",
    folder: initialPrefs.folder || "all",
    // Navigation stack: route = 'list' | 'chat' | 'settings' | 'tokens' | 'creds' | 'folders'
    route: initialRoute,
    foldersFrom: "settings",
    expandedFolder: "",
    activeChatId: initialChannel || null,
    highlightMsgId: null,
    avEditChannel: null,
    avDraft: { url: "", gradIndex: 0 },
    renameTarget: null, // { mode: 'channel' | 'folder-rename' | 'folder-create', id: string }
    ctxMsgId: null,
    expandedMsgs: new Set(),
    lastChatSig: "",
    lastChatHeadSig: "",
    lastChatBackSig: "",
    lastChatMenuSig: "",
    lastRemoteSig: "",
    pendingGestureSync: false
  };

  function stableObjEntries(obj) {
    if (!obj || typeof obj !== "object") return [];
    return Object.keys(obj).sort().map((k) => [k, obj[k]]);
  }

  function approvalSigTuple(ap) {
    if (!ap || !ap.id) return null;
    return [
      ap.id,
      effectiveApprovalStatus(ap),
      ap.decision || "",
      ap.decision_label || "",
      ap.consumed ? 1 : 0,
      ap.expires_at || "",
      ap.decided_at || ""
    ];
  }

  function effectiveApprovalStatus(ap, nowMs = Date.now()) {
    if (!ap) return "";
    if (ap.status === "pending" && ap.expires_at) {
      const exp = Date.parse(ap.expires_at);
      if (Number.isFinite(exp) && exp <= nowMs) return "expired";
    }
    return ap.status || "";
  }

  function formatCountdownSec(sec) {
    const s = Math.max(0, Math.ceil(sec));
    const m = Math.floor(s / 60);
    const r = s % 60;
    return `${String(m).padStart(2, "0")}:${String(r).padStart(2, "0")}`;
  }

  function isRejectOption(opt) {
    if (!opt) return false;
    const id = String(opt.id || "").toLowerCase();
    if (id === "reject" || id === "deny" || id === "cancel" || id === "decline") return true;
    return opt.style === "danger";
  }

  function isRejectDecision(ap) {
    if (!ap) return false;
    const dec = String(ap.decision || "").toLowerCase();
    if (dec === "reject" || dec === "deny" || dec === "cancel" || dec === "decline") return true;
    const opt = (Array.isArray(ap.options) ? ap.options : []).find((o) => o && o.id === ap.decision);
    return isRejectOption(opt);
  }

  function formatDecidedLabel(ap) {
    const raw = String((ap && (ap.decision_label || ap.decision)) || "已处理").trim();
    if (!raw) return "已处理";
    if (raw.startsWith("已")) return raw;
    if (/^(批准|同意|拒绝|驳回|取消|确认|放行|通过)/.test(raw)) return `已${raw}`;
    return `已选：${raw}`;
  }

  function computeRemoteSnapshotSig(messages, mutedChannels, channelMeta, folders) {
    return JSON.stringify([
      (Array.isArray(messages) ? messages : []).map((m) => [
        m.id || "",
        m.group || "",
        m.title || "",
        m.body || "",
        m.url || "",
        m.avatar || "",
        m.created_at || "",
        m.read ? 1 : 0,
        Array.isArray(m.images) ? m.images : [],
        Array.isArray(m.buttons) ? m.buttons : [],
        Array.isArray(m.kv) ? m.kv : [],
        approvalSigTuple(m.approval)
      ]),
      stableObjEntries(mutedChannels),
      stableObjEntries(channelMeta),
      Array.isArray(folders) ? folders : []
    ]);
  }
  state.lastRemoteSig = computeRemoteSnapshotSig(state.messages, state.mutedChannels, state.channelMeta, state.folders);

  const $ = (id) => document.getElementById(id);
  const darkMQ = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;

  function savePrefs() {
    try { localStorage.setItem(PREFS_KEY, JSON.stringify(state.prefs)); } catch {}
    syncSwPrefs();
  }

  function saveCache() {
    state.lastRemoteSig = computeRemoteSnapshotSig(state.messages, state.mutedChannels, state.channelMeta, state.folders);
    try {
      localStorage.setItem(CACHE_KEY, JSON.stringify({
        messages: state.messages.slice(0, 200),
        mutedChannels: state.mutedChannels,
        channelMeta: state.channelMeta,
        folders: state.folders
      }));
    } catch {}
  }

  function setAttrIfChanged(el, attr, val) {
    if (!el) return;
    if (el.getAttribute(attr) !== val) el.setAttribute(attr, val);
  }

  function setStylePropIfChanged(el, prop, val) {
    if (!el) return;
    if (el.style.getPropertyValue(prop) !== val) el.style.setProperty(prop, val);
  }

  function resolvedTheme() {
    if (state.prefs.theme === "system") {
      return darkMQ && darkMQ.matches ? "dark" : "light";
    }
    return state.prefs.theme === "light" ? "light" : "dark";
  }

  function appIconSrc(size = 192) {
    const key = state.prefs.appIcon === "whitepup" ? "whitepup" : "fatpup";
    return `/icon-${key}-${size}-v3.png`;
  }

  function syncAppIconLinks() {
    const key = state.prefs.appIcon === "whitepup" ? "whitepup" : "fatpup";
    setAttrIfChanged($("link-favicon"), "href", `/icon-${key}-64-v3.png`);
    setAttrIfChanged($("link-apple-icon"), "href", `/icon-${key}-180-v3.png`);
    setAttrIfChanged($("link-manifest"), "href", key === "whitepup" ? "/manifest.json?icon=whitepup" : "/manifest.json");
    const logo192 = `/icon-${key}-192-v3.png`;
    setAttrIfChanged($("auth-logo-img"), "src", logo192);
    setAttrIfChanged($("brand-mini-img"), "src", logo192);
  }

  function syncThemeColorMeta() {
    const isDark = resolvedTheme() === "dark";
    const col = isDark ? "#000000" : (state.route === "list" ? "#ffffff" : "#f2f2f7");
    setAttrIfChanged($("meta-theme-color"), "content", col);
    setStylePropIfChanged(document.documentElement, "--top-cap-bg", col);
    android?.onThemeChanged(isDark ? "dark" : "light", col);
  }

  let lastAppliedThemeKey = "";
  function applyThemeAndPalette() {
    const theme = resolvedTheme();
    const pal = PALETTES.find((p) => p.id === state.prefs.paletteId) || PALETTES[0];
    const themeKey = `${theme}|${pal.id}|${state.prefs.appIcon}`;
    if (themeKey !== lastAppliedThemeKey) {
      lastAppliedThemeKey = themeKey;
      const html = document.documentElement;
      if (html.dataset.theme !== theme) html.dataset.theme = theme;
      const isDark = theme === "dark";
      setStylePropIfChanged(html, "--accent", isDark ? pal.dark : pal.light);
      setStylePropIfChanged(html, "--on-accent", isDark ? pal.onDark : "#ffffff");
      setStylePropIfChanged(html, "--tint", isDark ? pal.darkTint : pal.lightTint);
      setStylePropIfChanged(html, "--code-bg", isDark ? "rgba(255,255,255,0.085)" : pal.lightTint);
      syncAppIconLinks();
    }
    syncThemeColorMeta();
    syncSettingsUI();
  }

  const NAV_APP_TAG = "onepush-nav-v1";
  const NAV_SESSION_ID = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
  const SWIPE_EDGE_DEADZONE_PX = 36;
  const navStack = [];
  let navExpectedPop = null;
  let navNoTransRaf1 = 0;
  let navNoTransRaf2 = 0;

  function makeNavEntry(route = state.route, channel = state.activeChatId || "", foldersFrom = state.foldersFrom || "settings") {
    return {
      route: route || "list",
      channel: route === "chat" ? (channel || "") : "",
      foldersFrom: route === "folders" ? (foldersFrom || "settings") : "settings"
    };
  }

  function navEntryUrl(entry) {
    const u = new URL(window.location.href);
    u.searchParams.delete("channel");
    u.searchParams.delete("view");
    u.searchParams.delete("msg");
    if (entry.route === "chat" && entry.channel) {
      u.searchParams.set("channel", entry.channel);
    } else if (["settings", "tokens", "creds", "folders"].includes(entry.route)) {
      u.searchParams.set("view", entry.route);
    }
    return u.pathname + (u.search ? u.search : "");
  }

  function navEntryMatches(a, b) {
    if (!a || !b) return false;
    return a.route === b.route
      && (a.channel || "") === (b.channel || "")
      && (a.foldersFrom || "settings") === (b.foldersFrom || "settings");
  }

  function buildHistoryState(entry, idx) {
    return {
      app: NAV_APP_TAG,
      sid: NAV_SESSION_ID,
      idx,
      route: entry.route,
      channel: entry.channel,
      foldersFrom: entry.foldersFrom
    };
  }

  function clearExpectedPop() {
    if (navExpectedPop?.timer) clearTimeout(navExpectedPop.timer);
    navExpectedPop = null;
  }

  function canNativeEdgeSwipeBack() {
    if (isIOSStandalone()) return false;
    const hs = window.history.state;
    const top = navStack[navStack.length - 1];
    return navStack.length > 1
      && Boolean(top && top.nativeBackSafe)
      && Boolean(hs && hs.app === NAV_APP_TAG && hs.sid === NAV_SESSION_ID && hs.idx === navStack.length - 1 && hs.idx > 0);
  }

  function initNavHistory() {
    const entry = { ...makeNavEntry(), nativeBackSafe: false };
    navStack.length = 0;
    navStack.push(entry);
    try {
      window.history.replaceState(buildHistoryState(entry, 0), "", navEntryUrl(entry));
    } catch {}
  }

  function commitNavForward(entry) {
    const top = navStack[navStack.length - 1];
    if (navEntryMatches(top, entry)) return;
    if (isIOSStandalone()) {
      // iOS 26 Standalone PWA: keep WebKit BackForwardList at length 1 (replaceState only)
      // so native left-edge swipe can never pop into a stuck about:blank browser bar;
      // full-width 60fps JS swipe-back handles all edge exits cleanly.
      const next = { ...entry, nativeBackSafe: false };
      navStack.push(next);
      try {
        window.history.replaceState(buildHistoryState(next, 0), "", navEntryUrl(next));
      } catch {}
      return;
    }
    const next = { ...entry, nativeBackSafe: true };
    if (navExpectedPop) {
      navStack.push(next);
      navExpectedPop.superseded = true;
      return;
    }
    navStack.push(next);
    const idx = navStack.length - 1;
    try {
      window.history.pushState(buildHistoryState(next, idx), "", navEntryUrl(next));
    } catch {}
  }

  function commitNavReplace(entry) {
    const top = navStack[navStack.length - 1];
    if (navEntryMatches(top, entry)) return;
    if (isIOSStandalone()) {
      const next = { ...entry, nativeBackSafe: false };
      if (navStack.length > 0) navStack[navStack.length - 1] = next;
      else navStack.push(next);
      try {
        window.history.replaceState(buildHistoryState(next, 0), "", navEntryUrl(next));
      } catch {}
      return;
    }
    const replaceIdx = navStack.length > 0 ? navStack.length - 1 : 0;
    const preserveSafe = replaceIdx > 0 && Boolean(top && top.nativeBackSafe);
    const next = { ...entry, nativeBackSafe: preserveSafe };
    if (navExpectedPop) {
      if (navStack.length > 0) navStack[navStack.length - 1] = next;
      else navStack.push(next);
      navExpectedPop.superseded = "replace";
      return;
    }
    if (navStack.length > 0) navStack[replaceIdx] = next;
    else navStack.push(next);
    try {
      window.history.replaceState(buildHistoryState(next, replaceIdx), "", navEntryUrl(next));
    } catch {}
  }

  function commitNavBack(targetEntry) {
    if (isIOSStandalone()) {
      const prevIdx = navStack.length - 2;
      if (prevIdx >= 0 && navEntryMatches(navStack[prevIdx], targetEntry)) {
        navStack.pop();
      } else {
        navStack.length = 0;
        navStack.push({ ...targetEntry, nativeBackSafe: false });
      }
      const cur = navStack[navStack.length - 1] || { ...targetEntry, nativeBackSafe: false };
      try {
        window.history.replaceState(buildHistoryState(cur, 0), "", navEntryUrl(cur));
      } catch {}
      return;
    }
    const hs = window.history.state;
    const prevIdx = navStack.length - 2;
    const canPop = prevIdx >= 0
      && navEntryMatches(navStack[prevIdx], targetEntry)
      && hs && hs.app === NAV_APP_TAG && hs.sid === NAV_SESSION_ID && hs.idx === navStack.length - 1;

    if (canPop) {
      navStack.pop();
      clearExpectedPop();
      navExpectedPop = {
        idx: prevIdx,
        superseded: false,
        timer: setTimeout(() => {
          const pending = navExpectedPop;
          navExpectedPop = null;
          if (!pending) return;
          const cur = navStack[navStack.length - 1] || targetEntry;
          try {
            window.history.replaceState(buildHistoryState(cur, navStack.length - 1), "", navEntryUrl(cur));
          } catch {}
        }, 300)
      };
      try {
        window.history.back();
        return;
      } catch {
        clearExpectedPop();
      }
    }

    const fallback = { ...targetEntry, nativeBackSafe: false };
    navStack.length = 0;
    navStack.push(fallback);
    try {
      window.history.replaceState(buildHistoryState(fallback, 0), "", navEntryUrl(fallback));
    } catch {}
  }

  function syncNavStackFromPopstate(entry, hs) {
    if (hs && hs.app === NAV_APP_TAG && hs.sid === NAV_SESSION_ID && typeof hs.idx === "number" && hs.idx >= 0) {
      if (hs.idx < navStack.length) {
        const prevSafe = Boolean(navStack[hs.idx]?.nativeBackSafe);
        navStack.length = hs.idx + 1;
        navStack[hs.idx] = { ...entry, nativeBackSafe: hs.idx > 0 ? prevSafe : false };
      } else {
        while (navStack.length < hs.idx) navStack.push({ ...makeNavEntry("list"), nativeBackSafe: navStack.length > 0 });
        navStack.push({ ...entry, nativeBackSafe: hs.idx > 0 });
      }
    } else {
      navStack.length = 0;
      navStack.push({ ...entry, nativeBackSafe: false });
    }
  }

  function resetAllSwipeDrags() {
    document.querySelectorAll(".nav-page").forEach((el) => {
      if (el.classList.contains("dragging") || el.style.transform || el.style.opacity) {
        el.classList.remove("dragging");
        el.style.transform = "";
        el.style.opacity = "";
      }
    });
  }

  function clearPendingNoTrans() {
    if (navNoTransRaf1) { cancelAnimationFrame(navNoTransRaf1); navNoTransRaf1 = 0; }
    if (navNoTransRaf2) { cancelAnimationFrame(navNoTransRaf2); navNoTransRaf2 = 0; }
  }

  function syncNavClasses(opts = {}) {
    const { instant = false, preserveDrag = false } = opts;
    const vp = $("nav-vp");
    if (!vp) return;
    clearPendingNoTrans();
    if (instant) {
      vp.classList.add("no-nav-transition");
    } else if (vp.classList.contains("no-nav-transition")) {
      vp.classList.remove("no-nav-transition");
      void vp.offsetWidth;
    }
    const r = state.route;
    const fldFromList = r === "folders" && state.foldersFrom === "list";
    vp.classList.toggle("has-sub", r !== "list");
    vp.classList.toggle("show-chat", r === "chat");
    vp.classList.toggle("show-settings", r === "settings" || r === "tokens" || r === "creds" || (r === "folders" && !fldFromList));
    vp.classList.toggle("has-l2", r === "tokens" || r === "creds" || (r === "folders" && !fldFromList));
    vp.classList.toggle("show-tokens", r === "tokens");
    vp.classList.toggle("show-creds", r === "creds");
    vp.classList.toggle("show-folders", r === "folders" && !fldFromList);
    vp.classList.toggle("show-folders-root", fldFromList);
    const activePageMap = {
      list: "page-list",
      chat: "page-chat",
      settings: "page-settings",
      tokens: "page-tokens",
      creds: "page-creds",
      folders: "page-folders"
    };
    const activePageId = activePageMap[r] || "page-list";
    vp.querySelectorAll(".nav-page").forEach((p) => {
      p.inert = p.id !== activePageId;
    });
    if (!preserveDrag) resetAllSwipeDrags();
    syncThemeColorMeta();
    if (instant) {
      // Keep transition disabled across paint/composite (WebKit CoreAnimation safety), then re-enable
      void vp.offsetWidth;
      vp.querySelectorAll(".nav-page").forEach((p) => { void window.getComputedStyle(p).transform; });
      navNoTransRaf1 = requestAnimationFrame(() => {
        navNoTransRaf1 = 0;
        navNoTransRaf2 = requestAnimationFrame(() => {
          navNoTransRaf2 = 0;
          vp.classList.remove("no-nav-transition");
        });
      });
    }
  }

  function esc(s) {
    return String(s || "").replace(/[&<>"']/g, (m) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[m]));
  }

  function fnvHash(str) {
    let h = 2166136261;
    for (let i = 0; i < str.length; i++) {
      h ^= str.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return (h >>> 0);
  }

  function defaultGradIdx(channel) {
    return fnvHash(channel || "默认频道") % 6;
  }

  function channelLetter(name) {
    const s = String(name || "O").trim();
    return s ? Array.from(s)[0].toUpperCase() : "O";
  }

  function isMuted(chName) {
    const until = state.mutedChannels[chName];
    if (until === undefined || until === null) return false;
    if (until === 0) return true;
    return Math.floor(Date.now() / 1000) < until;
  }

  function formatTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    const now = new Date();
    const diff = (now - d) / 1000;
    if (diff < 60) return "刚刚";
    const hh = String(d.getHours()).padStart(2, "0");
    const mm = String(d.getMinutes()).padStart(2, "0");
    if (d.toDateString() === now.toDateString()) return `${hh}:${mm}`;
    const yest = new Date(now);
    yest.setDate(now.getDate() - 1);
    if (d.toDateString() === yest.toDateString()) return `昨天 ${hh}:${mm}`;
    return `${d.getMonth() + 1}/${d.getDate()}`;
  }

  function formatDayLabel(iso) {
    if (!iso) return "今天";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "今天";
    const now = new Date();
    if (d.toDateString() === now.toDateString()) return `今天 · ${d.getMonth() + 1}月${d.getDate()}日`;
    const yest = new Date(now);
    yest.setDate(now.getDate() - 1);
    if (d.toDateString() === yest.toDateString()) return `昨天 · ${d.getMonth() + 1}月${d.getDate()}日`;
    return `${d.getMonth() + 1}月${d.getDate()}日`;
  }

  function middleEllipsis(str, head = 12, tail = 6) {
    const s = String(str || "");
    if (s.length <= head + tail + 2) return s;
    return `${s.slice(0, head)}…${s.slice(-tail)}`;
  }

  function extractOTP(text) {
    const s = String(text || "");
    const kw = "(?:验证码|校验码|动态码|安全码|短信码|确认码|一次性口令|动态口令|\\b(?:OTP|passcode|(?:verification|security|login|auth(?:entication)?|2fa|one[- ]time)\\s+code)\\b)";
    const isExcludedPrefix = (idx) => {
      const pre = s.slice(Math.max(0, idx - 12), idx);
      return /\d\.$/.test(pre) || /(?:\bpid\b|\bport\b|端口|进程号|编号|单号|#|v)\s*[:：=#-]?\s*$/i.test(pre);
    };
    const afterRe = new RegExp(`${kw}[^\\n\\d]{0,24}(\\d{4,8})(?!\\d|\\.\\d)`, "i");
    const m1 = afterRe.exec(s);
    if (m1) {
      const numIdx = m1.index + m1[0].lastIndexOf(m1[1]);
      if (!isExcludedPrefix(numIdx)) return m1[1];
    }
    const beforeRe = new RegExp(`(?:^|[^\\d])(\\d{4,8})(?!\\d|\\.\\d)[^\\n\\d]{0,16}${kw}`, "i");
    const m2 = beforeRe.exec(s);
    if (m2) {
      const numIdx = m2.index + m2[0].indexOf(m2[1]);
      if (!isExcludedPrefix(numIdx)) return m2[1];
    }
    return "";
  }

  function isTableSepLine(line) {
    const t = String(line || "").trim();
    if (!t.includes("|")) return false;
    const stripped = t.replace(/[|\s:-]/g, "");
    return stripped.length === 0 && t.includes("-");
  }

  function plainSummary(msg) {
    const src = String(msg.body || msg.title || "")
      .replace(/```[\s\S]*?```/g, " [代码] ")
      .replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, "$1")
      .replace(/\|\|([^|]+)\|\|/g, "••••");
    const rawLines = src.split(/\r?\n/);
    const out = [];
    for (let i = 0; i < rawLines.length; i++) {
      let line = rawLines[i].trim();
      if (!line) continue;
      if (isTableSepLine(line)) continue;
      if (line.includes("|") && i + 1 < rawLines.length && isTableSepLine(rawLines[i + 1])) continue;
      if (line.includes("|") && (line.startsWith("|") || line.endsWith("|"))) {
        const cells = line.replace(/^\|+|\|+$/g, "").split("|").map((c) => c.trim()).filter(Boolean);
        line = cells.join(" ");
      }
      line = line
        .replace(/^\s*(?:[-*+•]|\d+\.)\s+/, "")
        .replace(/^\s*(?:#{1,6}|>)\s*/, "")
        .replace(/[*`~_]/g, "")
        .replace(/\s+/g, " ")
        .trim();
      if (line) out.push(line);
    }
    const raw = out.join(" ").replace(/\s+/g, " ").trim();
    const apPrefix = (() => {
      if (!msg.approval || !msg.approval.id) return "";
      const st = effectiveApprovalStatus(msg.approval);
      if (st === "pending") return "[待审批] ";
      if (st === "decided") return `[${formatDecidedLabel(msg.approval)}] `;
      if (st === "expired") return "[已过期] ";
      return "";
    })();
    if (raw) return apPrefix + raw;
    if (msg.images && msg.images.length) return apPrefix + `[${msg.images.length} 张图片]`;
    return apPrefix + (msg.title || "新通知");
  }

  function flattenButtons(msg) {
    const out = [];
    if (Array.isArray(msg.buttons)) {
      for (const row of msg.buttons) {
        if (Array.isArray(row)) {
          for (const b of row) if (b && b.label) out.push(b);
        } else if (row && row.label) {
          out.push(row);
        }
      }
    }
    const otp = extractOTP(`${msg.title || ""}\n${msg.body || ""}`);
    if (otp && !out.some((b) => b.kind === "copy" && String(b.value || "").includes(otp))) {
      out.unshift({ label: "复制验证码", kind: "copy", value: otp, primary: true });
    }
    if (!out.some((b) => b.kind === "link") && msg.url && /^https?:\/\//i.test(msg.url)) {
      out.push({ label: "打开链接 ↗", kind: "link", url: msg.url, primary: out.length === 0 });
    }
    return out;
  }

  function buildChannels() {
    const map = new Map();
    for (const msg of state.messages) {
      const chName = (msg.group || "").trim() || "默认频道";
      if (!map.has(chName)) {
        const meta = state.channelMeta[chName] || {};
        const displayName = (meta.display_name || "").trim() || chName;
        map.set(chName, {
          id: chName,
          name: displayName,
          hasAlias: displayName !== chName,
          letter: channelLetter(displayName),
          avatarUrl: meta.avatar_url || "",
          gradIndex: typeof meta.grad_index === "number" ? meta.grad_index : defaultGradIdx(chName),
          pinned: !!meta.pinned,
          muted: isMuted(chName),
          folder: (meta.folder || "").trim(),
          unread: 0,
          latestAt: msg.created_at || "",
          latestTime: formatTime(msg.created_at),
          messages: []
        });
      }
      const ch = map.get(chName);
      if (!msg.read) ch.unread++;
      ch.messages.push(msg);
    }

    const list = [...map.values()];
    list.sort((a, b) => {
      if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
      if (a.muted !== b.muted) return a.muted ? 1 : -1;
      if ((a.unread > 0) !== (b.unread > 0)) return a.unread > 0 ? -1 : 1;
      return String(b.latestAt).localeCompare(String(a.latestAt));
    });
    return list;
  }

  function filterChannels(channels, folder = "all") {
    const q = state.searchQuery.trim().toLowerCase();
    return channels
      .filter((c) => {
        if (folder === "all") return true;
        if (folder === "unread") return c.unread > 0;
        return c.folder === folder;
      })
      .filter((c) => {
        if (!q) return true;
        return c.name.toLowerCase().includes(q) ||
          c.id.toLowerCase().includes(q) ||
          c.messages.some((m) => (m.title || "").toLowerCase().includes(q) || (m.body || "").toLowerCase().includes(q));
      });
  }

  function totalUnread(channels) {
    return channels.reduce((s, c) => s + (c.muted ? 0 : c.unread), 0);
  }

  function syncAppBadge(channels) {
    if (navigator && typeof navigator.setAppBadge === "function") {
      const n = totalUnread(channels);
      try {
        if (n > 0) navigator.setAppBadge(n);
        else if (typeof navigator.clearAppBadge === "function") navigator.clearAppBadge();
      } catch {}
    }
  }

  function patchAvatarBox(avEl, ch, sizeClass, overrideUrl = "") {
    if (!avEl) return;
    const grad = AVATAR_GRADS[(ch.gradIndex || 0) % AVATAR_GRADS.length].css;
    const letter = ch.letter || "O";
    const url = overrideUrl || ch.avatarUrl || "";
    const failedSameUrl = url && avEl.dataset.avFailedUrl === url;

    if (!avEl.classList.contains("av")) avEl.classList.add("av");
    if (!avEl.classList.contains(sizeClass)) avEl.classList.add(sizeClass);

    if (url && !failedSameUrl) {
      let img = avEl.firstElementChild;
      const reuseImg = img && img.tagName === "IMG" && img.getAttribute("src") === url && avEl.childNodes.length === 1;
      if (reuseImg) {
        if (img.getAttribute("alt") !== ch.name) img.setAttribute("alt", ch.name);
        if (avEl.dataset.fallbackGrad !== grad) avEl.dataset.fallbackGrad = grad;
        if (avEl.dataset.letter !== letter) avEl.dataset.letter = letter;
        return;
      }
      delete avEl.dataset.avFailedUrl;
      delete avEl.dataset.avGrad;
      avEl.dataset.fallbackGrad = grad;
      avEl.dataset.letter = letter;
      avEl.classList.add("has-img");
      avEl.style.background = "";
      avEl.textContent = "";
      img = document.createElement("img");
      img.decoding = "async";
      img.alt = ch.name;
      img.onload = () => avEl.classList.remove("is-loading");
      img.onerror = () => {
        avEl.dataset.avFailedUrl = url;
        avEl.classList.remove("has-img", "is-loading");
        avEl.dataset.avGrad = avEl.dataset.fallbackGrad || AVATAR_GRADS[0].css;
        avEl.style.background = avEl.dataset.avGrad;
        avEl.textContent = avEl.dataset.letter || "O";
      };
      img.setAttribute("src", url);
      if (!(img.complete && img.naturalWidth > 0)) avEl.classList.add("is-loading");
      else avEl.classList.remove("is-loading");
      avEl.appendChild(img);
      return;
    }

    if (!url && avEl.dataset.avFailedUrl) delete avEl.dataset.avFailedUrl;
    const alreadySameFallback =
      !avEl.classList.contains("has-img") &&
      !avEl.firstElementChild &&
      avEl.dataset.avGrad === grad &&
      avEl.textContent === letter;
    if (alreadySameFallback) return;

    avEl.classList.remove("has-img", "is-loading");
    avEl.dataset.avGrad = grad;
    avEl.style.background = grad;
    avEl.textContent = letter;
  }

  function renderAvatar(ch, sizeClass, clickEdit = false, overrideUrl = "") {
    const grad = AVATAR_GRADS[(ch.gradIndex || 0) % AVATAR_GRADS.length].css;
    const attr = clickEdit ? `data-edit-avatar="${esc(ch.id)}"` : "";
    const url = overrideUrl || ch.avatarUrl;
    if (url) {
      return `<div class="av ${sizeClass} has-img" ${attr} data-fallback-grad="${grad}" data-letter="${esc(ch.letter)}"><img src="${esc(url)}" alt="${esc(ch.name)}" decoding="async" onerror="window.__avFallback(this)" /></div>`;
    }
    return `<div class="av ${sizeClass}" ${attr} style="background:${grad};">${esc(ch.letter)}</div>`;
  }

  window.__avFallback = function (img) {
    const p = img.parentElement;
    if (!p) return;
    p.classList.remove("has-img", "is-loading");
    p.style.background = p.dataset.fallbackGrad || AVATAR_GRADS[0].css;
    p.textContent = p.dataset.letter || "O";
  };

  function isIOSStandalone() {
    const ua = navigator.userAgent || "";
    const isIOS = /iPad|iPhone|iPod/i.test(ua) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
    if (!isIOS) return false;
    return window.navigator.standalone === true
      || (typeof window.matchMedia === "function" && window.matchMedia("(display-mode: standalone)").matches);
  }

  function toSafariExternalUrl(rawUrl) {
    const u = String(rawUrl || "").trim();
    if (/^https:\/\//i.test(u)) return `x-safari-https://${u.slice(8)}`;
    if (/^http:\/\//i.test(u)) return `x-safari-http://${u.slice(7)}`;
    return "";
  }

  function openExternalUrlInIOSStandalone(rawUrl) {
    const safariUrl = toSafariExternalUrl(rawUrl);
    if (!safariUrl) return false;
    const a = document.createElement("a");
    a.href = safariUrl;
    a.rel = "noreferrer";
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    a.remove();
    return true;
  }

  function inlineMd(s, otp = "") {
    let out = esc(s);
    out = out.replace(/`([^`]+)`/g, (_, c) => {
      const isOtp = otp && c.replace(/\s+/g, "") === otp;
      return `<code class="md-code${isOtp ? " otp-code" : ""}" data-copy="${c}">${c}</code>`;
    });
    out = out.replace(/\|\|([^|]+)\|\|/g, (_, t) => `<span class="md-spoiler" data-spoiler>${t}</span>`);
    out = out.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, `<a href="$2" target="_blank" rel="noopener noreferrer" data-ext-link="$2">$1</a>`);
    out = out.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    out = out.replace(/\*([^*]+)\*/g, "<em>$1</em>");
    return out;
  }

  function renderMarkdown(md, otp = "") {
    const lines = String(md || "").split("\n");
    let html = "", i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (line.startsWith("```")) {
        const lang = line.slice(3).trim() || "code";
        const codeLines = [];
        i++;
        while (i < lines.length && !lines[i].startsWith("```")) { codeLines.push(lines[i]); i++; }
        const code = codeLines.join("\n");
        html += `<div class="md-pre" data-hscroll><div class="md-pre-head"><span>${esc(lang)}</span><button class="md-pre-copy" data-copy="${esc(code)}">复制</button></div><pre>${esc(code)}</pre></div>`;
        i++; continue;
      }
      if (line.startsWith("|") && i + 1 < lines.length && /^\|[\s:-]+\|/.test(lines[i + 1])) {
        const heads = line.split("|").slice(1, -1).map((s) => s.trim());
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].startsWith("|")) {
          rows.push(lines[i].split("|").slice(1, -1).map((s) => s.trim()));
          i++;
        }
        html += `<div class="md-table-wrap" data-hscroll><table class="md-table"><thead><tr>${heads.map((h) => `<th>${inlineMd(h, otp)}</th>`).join("")}</tr></thead><tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${inlineMd(c, otp)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`;
        continue;
      }
      if (line.startsWith("> ")) {
        const q = [];
        while (i < lines.length && lines[i].startsWith("> ")) { q.push(lines[i].slice(2)); i++; }
        html += `<div class="md-quote">${inlineMd(q.join("<br/>"), otp)}</div>`;
        continue;
      }
      if (line.startsWith("### ")) { html += `<h3>${inlineMd(line.slice(4), otp)}</h3>`; i++; continue; }
      if (line.startsWith("## ")) { html += `<h3>${inlineMd(line.slice(3), otp)}</h3>`; i++; continue; }
      if (line.startsWith("- ")) {
        const items = [];
        while (i < lines.length && lines[i].startsWith("- ")) { items.push(`<li>${inlineMd(lines[i].slice(2), otp)}</li>`); i++; }
        html += `<ul>${items.join("")}</ul>`;
        continue;
      }
      if (!line.trim()) { i++; continue; }
      html += `<p>${inlineMd(line, otp)}</p>`;
      i++;
    }
    return html;
  }

  function renderMediaGrid(images) {
    if (!images || !images.length) return "";
    const list = images.slice(0, 4);
    return `<div class="media-grid n${list.length}">${list.map((src, idx) => `<div class="media-cell"><img src="${esc(src)}" data-lightbox="${esc(src)}" data-lb-idx="${idx}" decoding="async" alt="" /></div>`).join("")}</div>`;
  }

  function messageMarkdownSource(msg) {
    const title = (msg.title || "").trim();
    const body = (msg.body || "").trim();
    if (body && title && title !== "One 通知" && title !== "简推通知" && title !== "新通知" && !body.startsWith("### " + title)) {
      return `### ${title}\n${body}`;
    }
    return body || title || "";
  }

  function renderKVList(kv) {
    if (!Array.isArray(kv) || !kv.length) return "";
    const rows = kv
      .filter((pair) => Array.isArray(pair) && (String(pair[0] || "").trim() || String(pair[1] || "").trim()))
      .map((pair) => `<div class="tg-kv-row"><span class="tg-kv-k">${esc(pair[0] || "")}</span><span class="tg-kv-v">${esc(pair[1] || "")}</span></div>`)
      .join("");
    return rows ? `<div class="tg-kv-list">${rows}</div>` : "";
  }

  function renderApprovalStatusBar(ap, msgTimeStr = "") {
    if (!ap || !ap.id) return "";
    const st = effectiveApprovalStatus(ap);
    if (st === "pending") {
      const remSec = ap.expires_at ? Math.max(0, (Date.parse(ap.expires_at) - Date.now()) / 1000) : 0;
      const urgent = remSec <= 30;
      return `
        <div class="tg-appr-bar" data-appr-bar="${esc(ap.id)}">
          <span class="tg-appr-state is-pending"><span class="tg-appr-dot" aria-hidden="true"></span>待审批</span>
          <span class="tg-appr-meta">剩余 <span class="tg-appr-cd ${urgent ? "is-urgent" : ""}" data-appr-countdown="${esc(ap.id)}" data-expires-at="${esc(ap.expires_at || "")}">${formatCountdownSec(remSec)}</span></span>
        </div>`;
    }
    if (st === "decided") {
      const rejected = isRejectDecision(ap);
      const iconSvg = rejected
        ? `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.3" stroke-linecap="round"><path d="M18 6 6 18M6 6l12 12"/></svg>`
        : `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>`;
      const decidedTime = ap.decided_at ? formatTime(ap.decided_at) : "";
      const timePart = decidedTime && decidedTime !== msgTimeStr
        ? (decidedTime === "刚刚" ? "刚刚处理" : `处理于 ${decidedTime}`)
        : "";
      const timeMeta = [timePart, ap.consumed ? "已核销" : ""].filter(Boolean).join(" · ");
      return `
        <div class="tg-appr-bar" data-appr-bar="${esc(ap.id)}">
          <span class="tg-appr-state is-decided ${rejected ? "is-rejected" : ""}">${iconSvg}${esc(formatDecidedLabel(ap))}</span>
          ${timeMeta ? `<span class="tg-appr-meta">${esc(timeMeta)}</span>` : ""}
        </div>`;
    }
    return `
      <div class="tg-appr-bar" data-appr-bar="${esc(ap.id)}">
        <span class="tg-appr-state is-expired"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>已过期</span>
        <span class="tg-appr-meta">超时未处理</span>
      </div>`;
  }

  const submittingApprovals = new Map(); // approvalId -> optionId

  function approvalOptionRank(opt) {
    if (isRejectOption(opt)) return 0;
    if (opt && opt.style === "primary") return 2;
    const id = String((opt && opt.id) || "").toLowerCase();
    if (id === "approve" || id === "confirm" || id === "allow" || id === "accept") return 2;
    return 1;
  }

  function renderApprovalActions(ap) {
    if (!ap || !ap.id || effectiveApprovalStatus(ap) !== "pending") return "";
    const opts = Array.isArray(ap.options) ? ap.options : [];
    if (!opts.length) return "";
    const orderedOpts = opts
      .map((opt, idx) => ({ opt, idx, rank: approvalOptionRank(opt) }))
      .sort((a, b) => (a.rank - b.rank) || (a.idx - b.idx))
      .map((x) => x.opt);
    const busyOpt = submittingApprovals.get(ap.id) || "";
    const isBusy = !!busyOpt;
    return `<div class="tg-appr-kb" data-appr-actions="${esc(ap.id)}">${orderedOpts.map((opt) => {
      const style = opt.style === "primary" ? "primary" : (opt.style === "danger" ? "danger" : "default");
      const text = busyOpt === opt.id ? "提交中…" : opt.label;
      return `<button type="button" class="tg-appr-btn is-${style}" data-appr-id="${esc(ap.id)}" data-appr-opt="${esc(opt.id)}" ${isBusy ? "disabled" : ""}>${esc(text)}</button>`;
    }).join("")}</div>`;
  }

  function renderMsgBody(msg, timeStr = "") {
    const md = messageMarkdownSource(msg);
    const otp = extractOTP(`${msg.title || ""}\n${msg.body || ""}`);
    const isLong = md.length > 110 || md.split("\n").length > 5;
    const clamped = state.prefs.clampLong && isLong && !state.expandedMsgs.has(msg.id);
    const hasExpandBtn = state.prefs.clampLong && isLong;
    const kvHtml = renderKVList(msg.kv);
    const apprBarHtml = renderApprovalStatusBar(msg.approval, timeStr);
    let bodyHtml = md ? renderMarkdown(md, otp) : "";
    let inlineTime = false;
    if (bodyHtml && !hasExpandBtn && !kvHtml && !apprBarHtml && timeStr) {
      if (/<\/p>$/.test(bodyHtml)) {
        bodyHtml = bodyHtml.replace(/<\/p>$/, `<span class="tg-time-spacer" aria-hidden="true"></span></p>`);
        inlineTime = true;
      } else if (/<\/li><\/ul>$/.test(bodyHtml)) {
        bodyHtml = bodyHtml.replace(/<\/li><\/ul>$/, `<span class="tg-time-spacer" aria-hidden="true"></span></li></ul>`);
        inlineTime = true;
      }
    }
    return {
      inlineTime,
      html: `
      ${bodyHtml ? `<div class="md-body ${clamped ? "clamped" : ""}">${bodyHtml}</div>` : ""}
      ${hasExpandBtn ? `<button class="md-expand" data-toggle-expand="${esc(msg.id)}">${clamped ? "展开全文" : "收起"}</button>` : ""}
      ${kvHtml}
      ${apprBarHtml}
    `
    };
  }

  let toastTimer;
  function showToast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("show"), 1800);
  }

  function copyText(text, feedback) {
    if (!text) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(() => {});
    } else {
      const ta = document.createElement("textarea");
      ta.value = text; ta.style.position = "fixed"; ta.style.opacity = "0";
      document.body.appendChild(ta); ta.select();
      try { document.execCommand("copy"); } catch {}
      document.body.removeChild(ta);
    }
    showToast(feedback || `已复制 ${text.length > 18 ? text.slice(0, 18) + "…" : text}`);
  }

  function showAuthGate(msg = "") {
    $("auth-err").textContent = msg;
    const gate = $("auth-gate");
    gate.inert = false;
    gate.classList.add("open");
    if ($("app-shell")) $("app-shell").inert = true;
    if (!$("auth-user-input").value) $("auth-user-input").value = state.username || "admin";
    setTimeout(() => $("auth-pass-input")?.focus(), 60);
  }

  function hideAuthGate() {
    android?.onAuthStateChanged(true);
    const gate = $("auth-gate");
    gate.classList.remove("open");
    gate.inert = true;
    syncDialogInertState();
    $("auth-err").textContent = "";
    $("auth-pass-input").value = "";
  }

  async function api(path, opts = {}) {
    const headers = { ...(opts.headers || {}) };
    if (state.sessionToken) headers["X-Session-Token"] = state.sessionToken;
    if (opts.json !== undefined) headers["Content-Type"] = "application/json";
    const res = await fetch(path, {
      method: opts.method || "GET",
      credentials: "same-origin",
      cache: "no-store",
      headers,
      body: opts.json !== undefined ? JSON.stringify(opts.json) : opts.body
    });
    const text = await res.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch {}
    if (res.status === 401) {
      if (!opts.skipAuthRedirect || path === "/api/config") android?.onAuthStateChanged(false);
      if (!opts.skipAuthRedirect) {
        state.authReady = false;
        state.sessionToken = "";
        saveStoredSession("", "");
        showAuthGate("登录已失效，请重新登录");
      }
      throw new Error(data.error || "unauthorized");
    }
    if (!res.ok) {
      const err = new Error(data.error || `HTTP ${res.status}`);
      err.status = res.status;
      err.data = data;
      throw err;
    }
    return data;
  }

  let lastResumeSync = 0;
  let fetchMessagesInFlight = null;
  let activeRowGestureCount = 0;
  let remoteSyncSeq = 0;
  // msgId -> { markSeq: number, doneSeq: number }
  // Monotonic read barrier: prevents stale in-flight GET /api/messages snapshots from
  // resurrecting unread counts while a local read mutation is in flight or newer than the GET.
  const optimisticReads = new Map();

  function beginOptimisticRead(msgIds) {
    const markSeq = ++remoteSyncSeq;
    const entries = [];
    for (const id of msgIds) {
      if (!id) continue;
      const entry = { markSeq, doneSeq: Infinity };
      optimisticReads.set(id, entry);
      entries.push([id, entry]);
    }
    return entries;
  }

  function finishOptimisticRead(entries) {
    if (!entries || !entries.length) return;
    const doneSeq = ++remoteSyncSeq;
    for (const [, entry] of entries) {
      entry.doneSeq = doneSeq;
    }
  }

  function applyOptimisticReads(messages, reqSeq) {
    if (!optimisticReads.size) return;
    const present = new Set();
    for (const m of messages) {
      if (!m || !m.id) continue;
      present.add(m.id);
      const rec = optimisticReads.get(m.id);
      if (!rec) continue;
      if (m.read) {
        if (rec.doneSeq < Infinity) optimisticReads.delete(m.id);
      } else if (reqSeq < rec.doneSeq) {
        m.read = true;
      } else {
        optimisticReads.delete(m.id);
      }
    }
    for (const [id, rec] of optimisticReads.entries()) {
      if (!present.has(id) && rec.doneSeq < Infinity) {
        optimisticReads.delete(id);
      }
    }
  }

  function isListGestureActive() {
    return activeRowGestureCount > 0;
  }

  async function fetchMessages(silent = true, opts = {}) {
    const force = !!opts.force;
    if (fetchMessagesInFlight) {
      if (!force) return fetchMessagesInFlight;
      await fetchMessagesInFlight.catch(() => {});
    }
    lastResumeSync = Date.now();
    const task = (async () => {
      try {
        const reqSeq = ++remoteSyncSeq;
        const data = await api("/api/messages");
        const nextMessages = Array.isArray(data.messages) ? data.messages : [];
        const nextMuted = data.muted_channels && typeof data.muted_channels === "object" ? data.muted_channels : {};
        const nextMeta = data.channel_meta && typeof data.channel_meta === "object" ? data.channel_meta : {};
        const nextFolders = Array.isArray(data.folders) ? data.folders : [];

        applyOptimisticReads(nextMessages, reqSeq);

        let autoReadCh = "";
        let autoReadEntries = null;
        if (state.route === "chat" && state.activeChatId && !document.hidden) {
          const activeId = state.activeChatId;
          const activeUnreadIds = [];
          for (const m of nextMessages) {
            const g = (m.group || "").trim() || "默认频道";
            if (!m.read && g === activeId) {
              m.read = true;
              if (m.id) activeUnreadIds.push(m.id);
            }
          }
          if (activeUnreadIds.length) {
            autoReadCh = activeId;
            autoReadEntries = beginOptimisticRead(activeUnreadIds);
          }
        }

        const nextSig = computeRemoteSnapshotSig(nextMessages, nextMuted, nextMeta, nextFolders);
        const hadEmptyBootPlaceholder = !state.hasLoadedRemote && state.messages.length === 0;
        const dataChanged = nextSig !== state.lastRemoteSig || hadEmptyBootPlaceholder;

        state.hasLoadedRemote = true;
        if (autoReadCh) {
          api("/api/channels/read", { method: "POST", json: { channel: autoReadCh } })
            .catch(() => {})
            .finally(() => finishOptimisticRead(autoReadEntries));
        }
        if (!dataChanged) return;

        state.messages = nextMessages;
        state.mutedChannels = nextMuted;
        state.channelMeta = nextMeta;
        state.folders = nextFolders;
        saveCache();

        if (isListGestureActive()) {
          state.pendingGestureSync = true;
          return;
        }
        render();
        if (state.route === "folders") renderFoldersPage();
      } catch (err) {
        if (!silent && err.message !== "unauthorized") showToast("同步失败：" + err.message);
      }
    })();
    fetchMessagesInFlight = task;
    try {
      await task;
    } finally {
      if (fetchMessagesInFlight === task) fetchMessagesInFlight = null;
    }
  }

  async function fetchTokensQuiet() {
    try {
      const res = await api("/api/tokens", { skipAuthRedirect: true });
      state.pushTokens = Array.isArray(res.tokens) ? res.tokens : [];
      state.pushTokensLoaded = true;
      syncSettingsUI();
      if (state.route === "tokens") renderTokensList();
    } catch {}
  }

  function patchExistingListRows(allChannels) {
    const scrollEl = $("tg-list-scroll");
    if (!scrollEl || scrollEl.dataset.emptySig) return;
    const byId = new Map(allChannels.map((c) => [c.id, c]));
    for (const child of Array.from(scrollEl.children)) {
      const chId = child.dataset && child.dataset.chId;
      if (!chId || !child.__refs || !child.__rowState) continue;
      const ch = byId.get(chId);
      if (ch) patchChannelRowShell(child, ch);
    }
  }

  function flushPendingListSync() {
    if (state.openChatTimer) {
      clearTimeout(state.openChatTimer);
      state.openChatTimer = null;
    }
    if (state.openingChatId) {
      state.openingChatId = null;
      $("tg-list-scroll")?.querySelectorAll(".tg-chat-row.is-opening").forEach((el) => el.classList.remove("is-opening"));
    }
    if (!state.pendingListSync) return;
    state.pendingListSync = false;
    const allChannels = buildChannels();
    renderFolderBar(allChannels);
    renderListRows(allChannels);
  }

  async function markChannelRead(chName, opts = {}) {
    let changed = false;
    const readIds = [];
    for (const m of state.messages) {
      const g = (m.group || "").trim() || "默认频道";
      if (!m.read && (!chName || g === chName)) {
        m.read = true;
        changed = true;
        if (m.id) readIds.push(m.id);
      }
    }
    if (!changed) return;
    const readEntries = beginOptimisticRead(readIds);
    saveCache();
    const allChannels = buildChannels();
    syncAppBadge(allChannels);
    renderFolderBar(allChannels);
    if (opts.deferListReorder) {
      // Keep row order stable while chat slides in, but patch badges & folder counts cleanly via single source
      patchExistingListRows(allChannels);
      state.pendingListSync = true;
    } else {
      state.pendingListSync = false;
      renderListRows(allChannels);
    }
    if (state.activeChatId && !opts.skipChatRender) renderChatRoom(allChannels, false);
    try {
      await api("/api/channels/read", { method: "POST", json: { channel: chName || "" } });
    } catch {} finally {
      finishOptimisticRead(readEntries);
    }
  }

  async function deleteMessageById(id) {
    const before = state.messages.length;
    state.messages = state.messages.filter((m) => m.id !== id);
    if (state.messages.length === before) return;
    saveCache();
    render();
    try {
      await api(`/api/messages/${encodeURIComponent(id)}`, { method: "DELETE" });
    } catch {
      showToast("删除同步失败");
      fetchMessages(true, { force: true });
    }
  }

  async function markFolderRead(folderId) {
    if (folderId === "all" || folderId === "unread") {
      await markChannelRead("");
      return;
    }
    const targetChs = filterChannels(buildChannels(), folderId).filter((c) => c.unread > 0);
    if (!targetChs.length) return;
    const chSet = new Set(targetChs.map((c) => c.id));
    const readIds = [];
    for (const m of state.messages) {
      const g = (m.group || "").trim() || "默认频道";
      if (!m.read && chSet.has(g)) {
        m.read = true;
        if (m.id) readIds.push(m.id);
      }
    }
    const readEntries = beginOptimisticRead(readIds);
    saveCache();
    render();
    try {
      await Promise.allSettled([...chSet].map((id) => api("/api/channels/read", { method: "POST", json: { channel: id } })));
    } finally {
      finishOptimisticRead(readEntries);
    }
  }

  async function setChannelFolder(chId, folderName) {
    const cur = state.channelMeta[chId] || {};
    state.channelMeta[chId] = { ...cur, folder: folderName };
    if (folderName && !state.folders.includes(folderName)) state.folders.push(folderName);
    saveCache();
    render();
    if (state.route === "folders") renderFoldersPage();
    try {
      const res = await api("/api/channels/config", { method: "POST", json: { channel: chId, folder: folderName } });
      if (res.channel_meta) state.channelMeta = res.channel_meta;
      if (Array.isArray(res.folders)) state.folders = res.folders;
      saveCache();
      render();
      if (state.route === "folders") renderFoldersPage();
    } catch {
      showToast("保存分组失败");
    }
  }

  async function saveChannelDisplayName(chId, displayName) {
    const cur = state.channelMeta[chId] || {};
    state.channelMeta[chId] = { ...cur, display_name: displayName };
    saveCache();
    render();
    try {
      const res = await api("/api/channels/config", { method: "POST", json: { channel: chId, display_name: displayName } });
      if (res.channel_meta) state.channelMeta = res.channel_meta;
      saveCache();
      render();
    } catch {
      showToast("重命名保存失败");
    }
  }

  async function toggleChannelPin(chName) {
    const cur = state.channelMeta[chName] || {};
    const nextPinned = !cur.pinned;
    state.channelMeta[chName] = { ...cur, pinned: nextPinned };
    saveCache();
    render();
    try {
      const res = await api("/api/channels/config", { method: "POST", json: { channel: chName, pinned: nextPinned } });
      if (res.channel_meta) { state.channelMeta = res.channel_meta; saveCache(); }
    } catch {
      showToast("保存置顶失败");
    }
  }

  async function toggleChannelMute(chName) {
    const muted = isMuted(chName);
    const hours = muted ? -1 : 0;
    if (muted) delete state.mutedChannels[chName];
    else state.mutedChannels[chName] = 0;
    saveCache();
    render();
    try {
      const res = await api("/api/channels/mute", { method: "POST", json: { channel: chName, duration_hours: hours } });
      if (res.muted_channels) { state.mutedChannels = res.muted_channels; saveCache(); }
    } catch {
      showToast("静音状态同步失败");
    }
  }

  async function sendTestPush() {
    const btn = $("send-test-btn");
    if (btn) btn.disabled = true;
    try {
      const res = await api("/api/push", {
        method: "POST",
        json: {
          title: "One 测试通知",
          body: "支持 **MarkdownV2**、`点击复制` 与 ||剧透隐藏||。\n> 自建直连通道运行正常。",
          group: "One",
          buttons: [[
            { label: "复制验证码", kind: "copy", value: "849201", primary: true },
            { label: "打开 One ↗", kind: "link", url: window.location.origin }
          ]]
        }
      });
      await fetchMessages(true, { force: true });
      if (android) showToast("测试消息已发送");
      else showToast(res.sent > 0 ? `已推送至 ${res.sent} 台设备` : "已写入消息流（本机未开启推送）");
    } catch (err) {
      showToast("测试推送失败：" + err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  }

  // ===================== LIST RENDERING (IME-SAFE LOCAL UPDATES) =====================
  function renderEmptyListState(allChannels) {
    if (!state.hasLoadedRemote && !allChannels.length) return `<div class="empty-state"></div>`;
    const q = state.searchQuery.trim();
    if (q) {
      return `
        <div class="empty-state">
          <div class="empty-search-icon">
            <svg width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg>
          </div>
          <div class="empty-title">未找到「${esc(q)}」</div>
          <button type="button" class="empty-btn secondary" id="empty-clear-search-btn">清空搜索</button>
        </div>
      `;
    }
    if (allChannels.length > 0 && state.folder !== "all") {
      const label = state.folder === "unread" ? "当前没有未读通知" : "该分类下暂无通知";
      return `
        <div class="empty-state">
          <div class="empty-title">${label}</div>
          <button type="button" class="empty-btn secondary" id="empty-reset-folder-btn">查看全部</button>
        </div>
      `;
    }
    return `
      <div class="empty-state">
        <div class="empty-icon"><img src="${appIconSrc(192)}" alt="One" /></div>
        <div class="empty-title">暂无通知</div>
        <button type="button" class="empty-btn" id="empty-test-btn">发送一条测试推送</button>
      </div>
    `;
  }

  function setActiveFolder(fid) {
    state.folder = fid || "all";
    state.prefs.folder = state.folder;
    savePrefs();
  }

  function createFolderTabEl(folderId) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "tg-folder-tab";
    btn.dataset.folder = folderId;
    const labelSpan = document.createElement("span");
    btn.appendChild(labelSpan);
    btn.__refs = { labelSpan, countSpan: null };

    let fLp = null, fLong = false;
    const clearFLp = () => { if (fLp) { clearTimeout(fLp); fLp = null; } };
    btn.addEventListener("pointerdown", (e) => {
      if (e.button === 2) return;
      fLong = false;
      clearFLp();
      fLp = setTimeout(() => {
        fLp = null;
        fLong = true;
        if (navigator.vibrate) try { navigator.vibrate(10); } catch {}
        openActiveFolderMenu(btn.dataset.folder, btn, { fromLongPress: true });
      }, 420);
    });
    btn.addEventListener("pointermove", clearFLp);
    btn.addEventListener("pointerup", clearFLp);
    btn.addEventListener("pointercancel", clearFLp);
    btn.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      clearFLp();
      openActiveFolderMenu(btn.dataset.folder, btn);
    });
    btn.onclick = () => {
      if (fLong) { fLong = false; return; }
      const fid = btn.dataset.folder;
      if (fid === state.folder) {
        openActiveFolderMenu(fid, btn);
        return;
      }
      setActiveFolder(fid);
      const chs = buildChannels();
      renderListRows(chs);
      renderFolderBar(chs);
    };
    return btn;
  }

  function renderFolderBar(allChannels) {
    const bar = $("tg-folder-bar");
    if (!bar) return;
    if (state.folder !== "all" && state.folder !== "unread" && !state.folders.includes(state.folder)) {
      setActiveFolder("all");
    }
    const unreadChCount = allChannels.filter((c) => c.unread > 0).length;
    const folders = [{ id: "all", label: "全部", count: 0, custom: false }];
    if (unreadChCount > 0 || state.folder === "unread") {
      folders.push({ id: "unread", label: "未读", count: totalUnread(allChannels), custom: false });
    }
    for (const fname of state.folders) {
      const fUnread = allChannels.filter((c) => c.folder === fname && !c.muted).reduce((s, c) => s + c.unread, 0);
      folders.push({ id: fname, label: fname, count: fUnread, custom: true });
    }
    if (folders.length <= 1 || state.searchQuery.trim()) {
      if (bar.style.display !== "none") bar.style.display = "none";
      if (bar.childNodes.length) bar.textContent = "";
      return;
    }
    if (bar.style.display !== "flex") bar.style.display = "flex";

    const existing = new Map();
    for (const child of Array.from(bar.children)) {
      if (child.dataset && child.dataset.folder !== undefined) existing.set(child.dataset.folder, child);
    }

    const desired = [];
    for (const f of folders) {
      let btn = existing.get(f.id);
      if (btn) {
        existing.delete(f.id);
      } else {
        btn = createFolderTabEl(f.id);
      }
      const active = state.folder === f.id;
      if (btn.classList.contains("active") !== active) btn.classList.toggle("active", active);
      if (btn.__refs.labelSpan.textContent !== f.label) btn.__refs.labelSpan.textContent = f.label;
      if (f.count > 0) {
        const countText = String(f.count);
        if (!btn.__refs.countSpan || !btn.__refs.countSpan.isConnected) {
          const cs = document.createElement("span");
          cs.className = "tg-tab-count";
          cs.textContent = countText;
          btn.appendChild(cs);
          btn.__refs.countSpan = cs;
        } else if (btn.__refs.countSpan.textContent !== countText) {
          btn.__refs.countSpan.textContent = countText;
        }
      } else if (btn.__refs.countSpan && btn.__refs.countSpan.isConnected) {
        btn.__refs.countSpan.remove();
        btn.__refs.countSpan = null;
      }
      desired.push(btn);
    }

    for (const stale of existing.values()) stale.remove();
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      if (bar.children[i] !== node) bar.insertBefore(node, bar.children[i] || null);
    }
  }

  const SVG_BELL_ON = `<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/></svg>`;
  const SVG_BELL_OFF = `<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8.7 3A6 6 0 0 1 18 8a21.3 21.3 0 0 0 .6 5"/><path d="M17 17H3s3-2 3-9a4.67 4.67 0 0 1 .3-1.7"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><line x1="2" y1="2" x2="22" y2="22"/></svg>`;
  const SVG_NAME_MUTE = `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" style="opacity:.46;flex-shrink:0;"><path d="M13.73 21a2 2 0 0 1-3.46 0"/><path d="M18.63 13A17.89 17.89 0 0 1 18 8"/><path d="M6.26 6.26A5.86 5.86 0 0 0 6 8c0 7-3 9-3 9h14"/><path d="M18 8a6 6 0 0 0-9.33-5"/><line x1="1" y1="1" x2="23" y2="23"/></svg>`;
  const SVG_PIN_MARK = `<svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor"><path d="M16 3l5 5-2 2-2-1-4 4 1 5-2 2-4-4-5 5-1-1 5-5-4-4 2-2 5 1 4-4-1-2z"/></svg>`;

  const SWIPE_FALLBACK_WIDTH = 216; // 3 buttons * 72px (--swipe-btn-w)
  function getSwipeTrayWidth(row) {
    const w = row?.parentElement?.querySelector(".tg-swipe-tray")?.offsetWidth || 0;
    return w > 0 ? w : SWIPE_FALLBACK_WIDTH;
  }

  let openSwipeRow = null;
  function setRowSwipeActive(row, active) {
    if (!row) return;
    const shell = row.closest(".tg-row-shell");
    if (!shell) return;
    if (row.__swipeHideTimer) {
      clearTimeout(row.__swipeHideTimer);
      row.__swipeHideTimer = null;
    }
    if (active) {
      shell.classList.add("is-swipe-active");
      return;
    }
    const hideIfClosed = () => {
      if (openSwipeRow === row) return;
      const m = /translateX\((-?\d+(?:\.\d+)?)px\)/.exec(row.style.transform || "");
      const pos = m ? parseFloat(m[1]) : 0;
      if (Math.abs(pos) < 0.5) shell.classList.remove("is-swipe-active");
    };
    const onEnd = (e) => {
      if (e.target !== row || e.propertyName !== "transform") return;
      row.removeEventListener("transitionend", onEnd);
      if (row.__swipeHideTimer) { clearTimeout(row.__swipeHideTimer); row.__swipeHideTimer = null; }
      hideIfClosed();
    };
    row.addEventListener("transitionend", onEnd);
    row.__swipeHideTimer = setTimeout(() => {
      row.removeEventListener("transitionend", onEnd);
      row.__swipeHideTimer = null;
      hideIfClosed();
    }, 260);
  }
  function closeOpenSwipe() {
    const prev = openSwipeRow;
    openSwipeRow = null;
    if (prev && prev.isConnected) {
      prev.style.transition = "";
      prev.style.transform = "translateX(0)";
      setRowSwipeActive(prev, false);
    }
  }

  let activeRowLp = null;
  let activeRowHold = null;
  function cancelAnyRowLp(scrollEl = $("tg-list-scroll")) {
    if (activeRowLp) { clearTimeout(activeRowLp); activeRowLp = null; }
    if (activeRowHold) { clearTimeout(activeRowHold); activeRowHold = null; }
    if (scrollEl) {
      scrollEl.querySelectorAll(".tg-chat-row.is-holding").forEach((el) => el.classList.remove("is-holding"));
    }
  }
  window.addEventListener("blur", () => cancelAnyRowLp());
  window.addEventListener("pointercancel", () => cancelAnyRowLp());
  document.addEventListener("visibilitychange", () => { if (document.hidden) cancelAnyRowLp(); });

  let listScrollBound = false;
  function ensureListScrollBound(scrollEl) {
    if (listScrollBound || !scrollEl) return;
    listScrollBound = true;
    scrollEl.onscroll = () => {
      cancelAnyRowLp(scrollEl);
      if (openSwipeRow) closeOpenSwipe();
    };
  }

  function askDeleteChannel(chId) {
    const ch = buildChannels().find((c) => c.id === chId);
    if (!ch) return;
    openConfirmDialog({
      title: `删除「${ch.name}」`,
      body: `将清空该频道下的 ${ch.messages.length} 条消息并从列表移除。频道别名、头像、分组与静音设置会保留，后续收到新推送时自动沿用。`,
      okText: "确认删除",
      okDanger: true,
      onConfirm: () => clearChannelMessages(ch.id)
    });
  }

  function createChannelRowShell(ch, scrollEl) {
    const shell = document.createElement("div");
    shell.className = "tg-row-shell";
    shell.dataset.chId = ch.id;
    shell.innerHTML = `
      <div class="tg-swipe-tray">
        <button type="button" class="tg-swipe-btn mute" data-toggle-mute="${esc(ch.id)}">
          <span class="tg-swipe-ico"></span>
          <span class="tg-swipe-lbl"></span>
        </button>
        <button type="button" class="tg-swipe-btn pin" data-toggle-pin="${esc(ch.id)}">
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z"/></svg>
          <span class="tg-swipe-lbl"></span>
        </button>
        <button type="button" class="tg-swipe-btn delete" data-delete-channel="${esc(ch.id)}">
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18"/><path d="M8 6V4h8v2"/><path d="M19 6l-1 14H6L5 6"/></svg>
          <span>删除</span>
        </button>
      </div>
      <div class="tg-chat-row" data-open-chat="${esc(ch.id)}">
        <div class="av av-54"></div>
        <div class="tg-chat-main">
          <div class="tg-chat-top">
            <div class="tg-chat-name"><span class="tg-chat-name-text"></span></div>
            <div class="tg-chat-time"></div>
          </div>
          <div class="tg-chat-bottom">
            <div class="tg-chat-preview"></div>
            <div class="tg-row-meta"></div>
          </div>
        </div>
      </div>
    `;

    const muteBtn = shell.querySelector("[data-toggle-mute]");
    const pinBtn = shell.querySelector("[data-toggle-pin]");
    const delBtn = shell.querySelector("[data-delete-channel]");
    const row = shell.querySelector(".tg-chat-row");
    const refs = {
      row,
      av: row.querySelector(".av"),
      muteIco: muteBtn.querySelector(".tg-swipe-ico"),
      muteLbl: muteBtn.querySelector(".tg-swipe-lbl"),
      pinLbl: pinBtn.querySelector(".tg-swipe-lbl"),
      nameWrap: row.querySelector(".tg-chat-name"),
      nameText: row.querySelector(".tg-chat-name-text"),
      nameMuteIcon: null,
      timeEl: row.querySelector(".tg-chat-time"),
      previewEl: row.querySelector(".tg-chat-preview"),
      metaEl: row.querySelector(".tg-row-meta"),
      pinMark: null,
      unreadBadge: null
    };
    shell.__refs = refs;
    shell.__rowState = {
      muted: null,
      pinned: null,
      name: null,
      latestTime: null,
      preview: null,
      unread: null
    };

    muteBtn.onclick = (e) => { e.stopPropagation(); closeOpenSwipe(); toggleChannelMute(shell.dataset.chId); };
    pinBtn.onclick = (e) => { e.stopPropagation(); closeOpenSwipe(); toggleChannelPin(shell.dataset.chId); };
    delBtn.onclick = (e) => { e.stopPropagation(); closeOpenSwipe(); askDeleteChannel(shell.dataset.chId); };

    let sx = 0, sy = 0, cur = 0, trayW = SWIPE_FALLBACK_WIDTH;
    let locked = null, moved = false, longPressed = false, closedOtherSwipe = false;
    let capturedPid = null, releaseHoldTimer = null, pointerActive = false;

    const clearReleaseHold = () => {
      if (releaseHoldTimer) { clearTimeout(releaseHoldTimer); releaseHoldTimer = null; }
    };

    row.addEventListener("pointerdown", (e) => {
      if (e.button === 2) return;
      clearReleaseHold();
      closedOtherSwipe = false;
      if (openSwipeRow && openSwipeRow !== row) {
        closeOpenSwipe();
        closedOtherSwipe = true;
      }
      if (!pointerActive) {
        pointerActive = true;
        activeRowGestureCount += 1;
      }
      sx = e.clientX; sy = e.clientY; locked = null; moved = false; longPressed = false;
      trayW = getSwipeTrayWidth(row);
      const m = /translateX\((-?\d+(?:\.\d+)?)px\)/.exec(row.style.transform || "");
      cur = m ? parseFloat(m[1]) : 0;
      cancelAnyRowLp(scrollEl);
      if (cur === 0 && !closedOtherSwipe) {
        // Delay press-hold visual so normal quick taps & vertical scrolls never flash
        activeRowHold = setTimeout(() => {
          activeRowHold = null;
          if (!moved && !locked && !longPressed) row.classList.add("is-holding");
        }, 140);
        activeRowLp = setTimeout(() => {
          activeRowLp = null;
          if (moved || locked) return;
          longPressed = true;
          row.classList.remove("is-holding");
          if (navigator.vibrate) try { navigator.vibrate(10); } catch {}
          openChannelRowMenu(row.dataset.openChat, { fromLongPress: true });
        }, 430);
      }
    });
    row.addEventListener("pointermove", (e) => {
      if (!sx) return;
      const dx = e.clientX - sx, dy = e.clientY - sy;
      if (Math.abs(dx) > 8 || Math.abs(dy) > 8) cancelAnyRowLp(scrollEl);
      if (!locked && (Math.abs(dx) > 8 || Math.abs(dy) > 8)) {
        locked = Math.abs(dx) > Math.abs(dy) * 1.25 ? "h" : "v";
        if (locked === "h") {
          row.style.transition = "none";
          if (row.setPointerCapture) {
            try { row.setPointerCapture(e.pointerId); capturedPid = e.pointerId; } catch {}
          }
        }
      }
      if (locked === "h") {
        moved = true;
        const next = Math.max(-trayW, Math.min(0, cur + dx));
        if (next < 0) setRowSwipeActive(row, true);
        row.style.transform = `translateX(${next}px)`;
      }
    });
    const end = (e) => {
      const wasHolding = row.classList.contains("is-holding");
      if (activeRowLp) { clearTimeout(activeRowLp); activeRowLp = null; }
      if (activeRowHold) { clearTimeout(activeRowHold); activeRowHold = null; }
      if (capturedPid !== null && row.releasePointerCapture) {
        try { row.releasePointerCapture(capturedPid); } catch {}
      }
      capturedPid = null;
      if (pointerActive) {
        pointerActive = false;
        activeRowGestureCount = Math.max(0, activeRowGestureCount - 1);
      }

      // If user held briefly (140..429ms) and releases for a tap, hand off highlight to onclick without flashing back
      if (wasHolding && e.type === "pointerup" && !moved && !locked && !longPressed && !closedOtherSwipe && cur === 0) {
        row.classList.remove("is-holding");
        row.classList.add("is-opening");
        releaseHoldTimer = setTimeout(() => {
          releaseHoldTimer = null;
          if (state.openingChatId !== row.dataset.openChat) row.classList.remove("is-opening");
        }, 80);
      } else {
        row.classList.remove("is-holding");
      }

      if (sx) {
        if (locked === "h") {
          row.style.transition = "";
          const m = /translateX\((-?\d+(?:\.\d+)?)px\)/.exec(row.style.transform || "");
          const pos = m ? parseFloat(m[1]) : 0;
          const openThreshold = -Math.max(56, Math.round(trayW * 0.34));
          if (pos < openThreshold) {
            setRowSwipeActive(row, true);
            row.style.transform = `translateX(${-trayW}px)`;
            openSwipeRow = row;
          } else {
            row.style.transform = "translateX(0)";
            if (openSwipeRow === row) openSwipeRow = null;
            setRowSwipeActive(row, false);
          }
        }
        if (moved) setTimeout(() => { moved = false; }, 0);
        sx = 0; locked = null;
      }

      if (!isListGestureActive() && state.pendingGestureSync) {
        state.pendingGestureSync = false;
        render();
        if (state.route === "folders") renderFoldersPage();
      }
    };
    row.addEventListener("pointerup", end);
    row.addEventListener("pointercancel", end);
    row.addEventListener("pointerleave", () => {
      if (locked !== "h" && capturedPid === null) {
        cancelAnyRowLp(scrollEl);
      }
    });
    row.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      cancelAnyRowLp(scrollEl);
      longPressed = true;
      openChannelRowMenu(row.dataset.openChat);
    });
    row.onclick = () => {
      clearReleaseHold();
      if (longPressed) { longPressed = false; return; }
      if (moved) return;
      if (closedOtherSwipe) { closedOtherSwipe = false; return; }
      if (openSwipeRow) { closeOpenSwipe(); return; }
      const targetId = row.dataset.openChat;
      if (!targetId) return;
      scrollEl.querySelectorAll(".tg-chat-row.is-opening").forEach((el) => {
        if (el !== row) el.classList.remove("is-opening");
      });
      state.openingChatId = targetId;
      row.classList.add("is-opening");
      let matchMsgId = null;
      const sq = state.searchQuery.trim().toLowerCase();
      if (sq) {
        const hitCh = buildChannels().find((c) => c.id === targetId);
        const hitMsg = hitCh?.messages.find((m) => (m.title || "").toLowerCase().includes(sq) || (m.body || "").toLowerCase().includes(sq));
        if (hitMsg) matchMsgId = hitMsg.id;
      }
      openChat(targetId, { highlightMsgId: matchMsgId });
    };

    return shell;
  }

  function patchChannelRowShell(shell, ch) {
    const refs = shell.__refs;
    const prev = shell.__rowState;

    const isOpening = state.openingChatId === ch.id;
    if (refs.row.classList.contains("is-opening") !== isOpening) {
      refs.row.classList.toggle("is-opening", isOpening);
    }

    patchAvatarBox(refs.av, ch, "av-54");

    if (prev.muted !== ch.muted) {
      refs.muteIco.innerHTML = ch.muted ? SVG_BELL_ON : SVG_BELL_OFF;
      refs.muteLbl.textContent = ch.muted ? "响铃" : "静音";
      if (ch.muted) {
        if (!refs.nameMuteIcon) {
          const tmp = document.createElement("span");
          tmp.innerHTML = SVG_NAME_MUTE;
          refs.nameMuteIcon = tmp.firstElementChild;
        }
        if (refs.nameMuteIcon && !refs.nameMuteIcon.isConnected) refs.nameWrap.appendChild(refs.nameMuteIcon);
      } else if (refs.nameMuteIcon && refs.nameMuteIcon.isConnected) {
        refs.nameMuteIcon.remove();
      }
      prev.muted = ch.muted;
    }

    if (prev.pinned !== ch.pinned) {
      refs.pinLbl.textContent = ch.pinned ? "取消置顶" : "置顶";
      if (ch.pinned) {
        if (!refs.pinMark) {
          const sp = document.createElement("span");
          sp.className = "tg-pin-mark";
          sp.setAttribute("aria-label", "已置顶");
          sp.innerHTML = SVG_PIN_MARK;
          refs.pinMark = sp;
        }
        if (!refs.pinMark.isConnected) refs.metaEl.insertBefore(refs.pinMark, refs.metaEl.firstChild);
      } else if (refs.pinMark && refs.pinMark.isConnected) {
        refs.pinMark.remove();
      }
      prev.pinned = ch.pinned;
    }

    if (prev.name !== ch.name) {
      refs.nameText.textContent = ch.name;
      prev.name = ch.name;
    }

    if (prev.latestTime !== ch.latestTime) {
      refs.timeEl.textContent = ch.latestTime;
      prev.latestTime = ch.latestTime;
    }

    const preview = plainSummary(ch.messages[0]);
    if (prev.preview !== preview) {
      refs.previewEl.textContent = preview;
      prev.preview = preview;
    }

    const unreadKey = ch.unread > 0 ? `${ch.unread}|${ch.muted ? 1 : 0}` : "0";
    if (prev.unread !== unreadKey) {
      if (ch.unread > 0) {
        if (!refs.unreadBadge) {
          const sp = document.createElement("span");
          sp.className = "tg-unread-badge";
          refs.unreadBadge = sp;
        }
        if (refs.unreadBadge.classList.contains("muted") !== ch.muted) {
          refs.unreadBadge.classList.toggle("muted", ch.muted);
        }
        const txt = String(ch.unread);
        if (refs.unreadBadge.textContent !== txt) refs.unreadBadge.textContent = txt;
        if (!refs.unreadBadge.isConnected) refs.metaEl.appendChild(refs.unreadBadge);
      } else if (refs.unreadBadge && refs.unreadBadge.isConnected) {
        refs.unreadBadge.remove();
      }
      prev.unread = unreadKey;
    }
  }

  function renderListRows(allChannels) {
    const scrollEl = $("tg-list-scroll");
    if (!scrollEl) return;
    ensureListScrollBound(scrollEl);
    const list = filterChannels(allChannels, state.folder);
    if (!list.length) {
      const emptySig = `${state.hasLoadedRemote ? 1 : 0}|${allChannels.length}|${state.folder}|${state.searchQuery.trim()}|${state.prefs.appIcon}`;
      if (scrollEl.dataset.emptySig === emptySig) return;
      closeOpenSwipe();
      scrollEl.dataset.emptySig = emptySig;
      scrollEl.innerHTML = renderEmptyListState(allChannels);
      const clearBtn = $("empty-clear-search-btn");
      if (clearBtn) clearBtn.onclick = () => {
        state.searchQuery = "";
        $("tg-search-input").value = "";
        $("tg-search-clear").classList.remove("show");
        render();
      };
      const resetFolderBtn = $("empty-reset-folder-btn");
      if (resetFolderBtn) resetFolderBtn.onclick = () => { setActiveFolder("all"); render(); };
      const testBtn = $("empty-test-btn");
      if (testBtn) testBtn.onclick = () => sendTestPush();
      return;
    }

    if (scrollEl.dataset.emptySig) {
      delete scrollEl.dataset.emptySig;
      scrollEl.textContent = "";
    }

    const existing = new Map();
    for (const child of Array.from(scrollEl.children)) {
      if (child.dataset && child.dataset.chId) existing.set(child.dataset.chId, child);
    }

    const desired = [];
    for (const ch of list) {
      let shell = existing.get(ch.id);
      if (shell) {
        existing.delete(ch.id);
      } else {
        shell = createChannelRowShell(ch, scrollEl);
      }
      patchChannelRowShell(shell, ch);
      desired.push(shell);
    }

    for (const stale of existing.values()) {
      if (openSwipeRow && stale.contains(openSwipeRow)) openSwipeRow = null;
      stale.remove();
    }

    for (let i = 0; i < desired.length; i++) {
      const shell = desired[i];
      if (scrollEl.children[i] !== shell) {
        scrollEl.insertBefore(shell, scrollEl.children[i] || null);
      }
    }
  }

  // Unified channel governance menu builder (identical wording, icons & order across chat header & list menu)
  function buildChannelMenuMarkup(ch, { itemClass = "ctx-item", includeRead = false, idPrefix = "" } = {}) {
    const items = [];
    if (includeRead && ch.unread > 0) {
      items.push(`
        <button type="button" class="${itemClass} active" ${idPrefix ? `id="${idPrefix}-read"` : ""} data-ch-act="read">
          <span>标为已读 (${ch.unread})</span>
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M18 6 7 17l-5-5"/><path d="m22 10-7.5 7.5L13 16"/></svg>
        </button>
      `);
    }
    items.push(`
      <button type="button" class="${itemClass}" ${idPrefix ? `id="${idPrefix}-pin"` : ""} data-ch-act="pin">
        <span>${ch.pinned ? "取消置顶" : "置顶频道"}</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z"/></svg>
      </button>
      <button type="button" class="${itemClass}" ${idPrefix ? `id="${idPrefix}-mute"` : ""} data-ch-act="mute">
        <span>${ch.muted ? "取消静音" : "静音通知"}</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">${ch.muted ? `<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>` : `<path d="M8.7 3A6 6 0 0 1 18 8a21.3 21.3 0 0 0 .6 5"/><path d="M17 17H3s3-2 3-9a4.67 4.67 0 0 1 .3-1.7"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><line x1="2" y1="2" x2="22" y2="22"/>`}</svg>
      </button>
      <button type="button" class="${itemClass}" ${idPrefix ? `id="${idPrefix}-folder"` : ""} data-ch-act="folder">
        <span>${ch.folder ? `分组 · ${esc(ch.folder)}` : "移至分组"}</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>
      </button>
      <button type="button" class="${itemClass}" ${idPrefix ? `id="${idPrefix}-rename"` : ""} data-ch-act="rename">
        <span>重命名频道</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>
      </button>
      <button type="button" class="${itemClass}" ${idPrefix ? `id="${idPrefix}-avatar"` : ""} data-ch-act="avatar">
        <span>更换头像</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="4"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="m21 15-5-5L5 21"/></svg>
      </button>
      <button type="button" class="${itemClass} danger" ${idPrefix ? `id="${idPrefix}-clear"` : ""} data-ch-act="clear" style="color:var(--danger);">
        <span>清空频道消息</span>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" style="color:var(--danger);"><path d="M3 6h18"/><path d="M8 6V4h8v2"/><path d="M19 6l-1 14H6L5 6"/></svg>
      </button>
    `);
    return items.join("");
  }

  function bindChannelMenuHandlers(container, ch, closeFn) {
    container.querySelectorAll("[data-ch-act]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const act = btn.dataset.chAct;
        if (act === "clear") {
          if (btn.dataset.armed !== "1") {
            btn.dataset.armed = "1";
            btn.querySelector("span").textContent = `确认清空 (${ch.messages.length} 条)`;
            return;
          }
          closeFn();
          await clearChannelMessages(ch.id);
          return;
        }
        closeFn();
        if (act === "read") {
          await markChannelRead(ch.id);
        } else if (act === "pin") {
          toggleChannelPin(ch.id);
        } else if (act === "mute") {
          toggleChannelMute(ch.id);
        } else if (act === "folder") {
          openChannelFolderPicker(ch.id);
        } else if (act === "rename") {
          openRenameDialog({ mode: "channel", id: ch.id, cur: ch.hasAlias ? ch.name : "" });
        } else if (act === "avatar") {
          openAvatarDialog(ch.id);
        }
      };
    });
  }

  // ===================== CHAT ROOM RENDERING (A1 BOTTOM-ALIGNED AVATAR & LONG-PRESS MENU) =====================
  function closeChMenu() {
    $("ch-menu-pop")?.classList.remove("open");
  }

  function renderChatRoom(allChannels, scrollToBottom = false) {
    const ch = allChannels.find((c) => c.id === state.activeChatId);
    if (!ch) {
      if (state.route === "chat" && state.hasLoadedRemote) {
        closeChat();
      }
      return;
    }

    const otherUnread = allChannels.reduce((s, c) => s + (c.id === ch.id || c.muted ? 0 : c.unread), 0);
    const backSig = String(otherUnread);
    if (backSig !== state.lastChatBackSig) {
      state.lastChatBackSig = backSig;
      $("chat-back-btn").innerHTML = `
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"><path d="m15 18-6-6 6-6"/></svg>
        ${otherUnread > 0 ? `<span class="nav-back-badge">${otherUnread}</span>` : `<span>One</span>`}
      `;
    }
    const titleEl = $("chat-title");
    if (titleEl.textContent !== ch.name) titleEl.textContent = ch.name;
    const subEl = $("chat-sub");
    if (ch.muted) {
      if (subEl.textContent !== "已静音") subEl.textContent = "已静音";
      if (subEl.style.display !== "block") subEl.style.display = "block";
    } else if (subEl.style.display !== "none") {
      subEl.style.display = "none";
    }

    // Header right: single 34px channel avatar acting as channel menu trigger (in-place keyed reuse)
    const headAvWrap = $("chat-head-av");
    let avEl = headAvWrap.firstElementChild;
    if (!avEl || !avEl.classList.contains("av")) {
      headAvWrap.textContent = "";
      avEl = document.createElement("div");
      avEl.className = "av av-34";
      avEl.onclick = (e) => {
        e.stopPropagation();
        $("ch-menu-pop").classList.toggle("open");
      };
      headAvWrap.appendChild(avEl);
    }
    patchAvatarBox(avEl, ch, "av-34");

    const menuPop = $("ch-menu-pop");
    const menuSig = `${ch.id}|${ch.pinned ? 1 : 0}|${ch.muted ? 1 : 0}|${ch.folder || ""}|${ch.name}|${ch.hasAlias ? 1 : 0}`;
    if (menuSig !== state.lastChatMenuSig) {
      state.lastChatMenuSig = menuSig;
      menuPop.innerHTML = buildChannelMenuMarkup(ch, { itemClass: "ch-menu-item", includeRead: false, idPrefix: "ch-act" });
      bindChannelMenuHandlers(menuPop, ch, closeChMenu);
    }

    // Chronological oldest -> newest; show 42px avatar bottom-aligned strictly to bubble tail (above inline buttons)
    const chronological = [...ch.messages].reverse();
    let lastDay = "";
    const parts = [];
    for (let idx = 0; idx < chronological.length; idx++) {
      const m = chronological[idx];
      const day = formatDayLabel(m.created_at);
      const next = chronological[idx + 1];
      const nextDay = next ? formatDayLabel(next.created_at) : "";
      const isFirstInDay = day !== lastDay;
      const isLastInRun = !next || nextDay !== day;

      if (isFirstInDay) {
        parts.push(`<div class="tg-date-row"><span class="tg-date-pill">${esc(day)}</span></div>`);
        lastDay = day;
      }

      const btns = flattenButtons(m);
      const tight = !isFirstInDay && idx > 0;
      const timeStr = formatTime(m.created_at);
      const bodyRes = renderMsgBody(m, timeStr);
      parts.push(`
        <div class="tg-msg-item ${tight ? "tight" : ""}">
          <div class="tg-msg-row">
            <div class="tg-av-slot">
              ${isLastInRun ? renderAvatar(ch, "av-42", true, m.avatar) : ""}
            </div>
            <div class="tg-msg-bubble-wrap">
              <div class="tg-bubble ${isLastInRun ? "has-tail" : ""}" data-msg-bubble="${esc(m.id)}">
                ${renderMediaGrid(m.images)}
                <div class="tg-bubble-pad">
                  ${bodyRes.html}
                  <div class="tg-bubble-meta ${bodyRes.inlineTime ? "inline-time" : ""}"><span class="tg-msg-time">${esc(timeStr)}</span></div>
                </div>
              </div>
            </div>
          </div>
          ${renderApprovalActions(m.approval)}
          ${btns.length ? `<div class="tg-inline-kb">${btns.map((b) => {
            if (b.kind === "link" && toSafariExternalUrl(b.url)) {
              const safeUrl = String(b.url).trim();
              return `<a class="tg-kb-btn ${b.primary ? "primary" : ""}" href="${esc(safeUrl)}" target="_blank" rel="noopener noreferrer" data-ext-link="${esc(safeUrl)}">${esc(b.label)}</a>`;
            }
            return `<button type="button" class="tg-kb-btn ${b.primary ? "primary" : ""}" data-inline-btn='${esc(JSON.stringify(b))}'>${esc(b.label)}</button>`;
          }).join("")}</div>` : ""}
        </div>
      `);
    }

    const canvas = $("chat-canvas");
    const chatSig = JSON.stringify({
      id: ch.id,
      name: ch.name,
      av: ch.avatarUrl || "",
      g: ch.gradIndex,
      clamp: state.prefs.clampLong,
      exp: [...state.expandedMsgs].sort(),
      busy: [...submittingApprovals.entries()].sort(),
      msgs: chronological.map((m) => [
        m.id,
        m.created_at,
        m.title || "",
        m.body || "",
        m.avatar || "",
        (m.images || []).length,
        Array.isArray(m.kv) ? m.kv : [],
        approvalSigTuple(m.approval)
      ])
    });

    if (chatSig !== state.lastChatSig) {
      const wasAtBottom = scrollToBottom || (canvas.scrollHeight - canvas.scrollTop - canvas.clientHeight < 48);
      state.lastChatSig = chatSig;
      canvas.innerHTML = `<div class="tg-chat-stack">${parts.join("")}</div>`;
      bindChatDelegates(canvas);
      if (state.highlightMsgId) {
        const hitEl = canvas.querySelector(`[data-msg-bubble="${CSS.escape(state.highlightMsgId)}"]`);
        state.highlightMsgId = null;
        if (hitEl) {
          hitEl.scrollIntoView({ block: "center" });
          hitEl.classList.add("is-search-hit");
          setTimeout(() => hitEl.classList.remove("is-search-hit"), 1700);
        } else if (wasAtBottom) {
          canvas.scrollTop = canvas.scrollHeight;
        }
      } else if (wasAtBottom) {
        canvas.scrollTop = canvas.scrollHeight;
      }
    } else if (state.highlightMsgId) {
      const hitEl = canvas.querySelector(`[data-msg-bubble="${CSS.escape(state.highlightMsgId)}"]`);
      state.highlightMsgId = null;
      if (hitEl) {
        hitEl.scrollIntoView({ block: "center" });
        hitEl.classList.add("is-search-hit");
        setTimeout(() => hitEl.classList.remove("is-search-hit"), 1700);
      }
    } else if (scrollToBottom) {
      canvas.scrollTop = canvas.scrollHeight;
    }
  }

  function bindChatDelegates(canvas) {
    canvas.querySelectorAll("[data-copy]").forEach((el) => {
      el.onclick = (e) => {
        e.stopPropagation(); copyText(el.dataset.copy);
        if (el.classList.contains("md-code")) {
          el.classList.add("copied");
          setTimeout(() => el.classList.remove("copied"), 900);
        }
      };
    });
    canvas.querySelectorAll("[data-spoiler]").forEach((el) => {
      el.onclick = (e) => { e.stopPropagation(); el.classList.toggle("revealed"); };
    });
    canvas.querySelectorAll("[data-toggle-expand]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const id = btn.dataset.toggleExpand;
        if (state.expandedMsgs.has(id)) state.expandedMsgs.delete(id);
        else state.expandedMsgs.add(id);
        renderChatRoom(buildChannels(), false);
      };
    });
    canvas.querySelectorAll("a[data-ext-link]").forEach((linkEl) => {
      linkEl.onclick = (e) => {
        e.stopPropagation();
        if (!isIOSStandalone()) return;
        const rawUrl = linkEl.dataset.extLink || linkEl.getAttribute("href") || "";
        if (openExternalUrlInIOSStandalone(rawUrl)) {
          e.preventDefault();
        }
      };
    });
    canvas.querySelectorAll("[data-appr-id][data-appr-opt]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const apprId = btn.dataset.apprId || "";
        const optId = btn.dataset.apprOpt || "";
        handleApprovalButtonClick(apprId, optId);
      };
    });
    canvas.querySelectorAll("[data-inline-btn]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        try {
          const b = JSON.parse(btn.dataset.inlineBtn);
          if (b.kind === "copy") copyText(b.value || b.label);
          else showToast(`已触发：${b.label}`);
        } catch {}
      };
    });
    canvas.querySelectorAll("[data-edit-avatar]").forEach((el) => {
      el.onclick = (e) => { e.stopPropagation(); closeChMenu(); openAvatarDialog(el.dataset.editAvatar); };
    });
    canvas.querySelectorAll("[data-lightbox]").forEach((img) => {
      img.onclick = (e) => { e.stopPropagation(); openLightbox(img.dataset.lightbox, img); };
    });

    // Single tap opens clean centered maskless context menu; long-press is reserved for native text selection
    canvas.querySelectorAll("[data-msg-bubble]").forEach((bubble) => {
      let downX = 0, downY = 0, hasDown = false, hadSelOnDown = false, lastPointerType = "";
      const hasActiveSelection = () => !!(window.getSelection && window.getSelection().toString().trim());
      const interactiveSel = "a,button,[data-copy],[data-lightbox],[data-spoiler],[data-toggle-expand]";
      bubble.addEventListener("pointerdown", (e) => {
        downX = e.clientX;
        downY = e.clientY;
        hasDown = true;
        lastPointerType = e.pointerType || "";
        hadSelOnDown = hasActiveSelection();
      }, { passive: true });
      bubble.addEventListener("click", (e) => {
        const moved = hasDown && Math.hypot(e.clientX - downX, e.clientY - downY) > 10;
        const hadSel = hadSelOnDown;
        hasDown = false;
        hadSelOnDown = false;
        if (e.target.closest(interactiveSel)) return;
        if (hadSel || hasActiveSelection() || moved) return;
        const rect = bubble.getBoundingClientRect();
        const hasPt = e.clientX !== 0 || e.clientY !== 0;
        openMsgContextMenu(bubble.dataset.msgBubble, {
          x: hasPt ? e.clientX : rect.left + rect.width / 2,
          y: hasPt ? e.clientY : rect.top + rect.height / 2
        });
      });
      bubble.addEventListener("contextmenu", (e) => {
        if (lastPointerType === "touch") return;
        if (hasActiveSelection()) return;
        e.preventDefault();
        openMsgContextMenu(bubble.dataset.msgBubble, { x: e.clientX, y: e.clientY });
      });
    });
  }

  // ===================== NAVIGATION ACTIONS & RIGHT-SWIPE BACK =====================
  function openChat(chName, opts = {}) {
    closeChMenu();
    if (state.openChatTimer) {
      clearTimeout(state.openChatTimer);
      state.openChatTimer = null;
    }
    if (state.closeChatTimer) {
      clearTimeout(state.closeChatTimer);
      state.closeChatTimer = null;
    }
    state.activeChatId = chName;
    state.highlightMsgId = opts.highlightMsgId || null;
    state.route = "chat";
    // Render & anchor to bottom synchronously BEFORE slide-in starts (zero vertical jump)
    renderChatRoom(buildChannels(), true);
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) {
      const navEntry = makeNavEntry("chat", chName);
      if (opts.replaceHistory) commitNavReplace(navEntry);
      else commitNavForward(navEntry);
    }
    if (opts.instant) {
      state.openingChatId = null;
      $("tg-list-scroll")?.querySelectorAll(".tg-chat-row.is-opening").forEach((el) => el.classList.remove("is-opening"));
      markChannelRead(chName, { deferListReorder: false, skipChatRender: true });
    } else {
      markChannelRead(chName, { deferListReorder: true, skipChatRender: true });
      state.openChatTimer = setTimeout(() => {
        flushPendingListSync();
      }, 400);
    }
  }

  function closeChat(opts = {}) {
    closeChMenu();
    if (state.closeChatTimer) {
      clearTimeout(state.closeChatTimer);
      state.closeChatTimer = null;
    }
    if (state.activeChatId) {
      markChannelRead(state.activeChatId, { deferListReorder: false, skipChatRender: true });
    }
    // For non-swipe exit (button/Esc/popstate), sync deferred list order BEFORE slide-out starts
    // so frame 0 of the revealed list is already in final settled state.
    if (!opts.fromSwipe) {
      flushPendingListSync();
    } else {
      if (state.openChatTimer) {
        clearTimeout(state.openChatTimer);
        state.openChatTimer = null;
      }
      state.openingChatId = null;
      $("tg-list-scroll")?.querySelectorAll(".tg-chat-row.is-opening").forEach((el) => el.classList.remove("is-opening"));
    }
    state.route = "list";
    // Update nav classes BEFORE releasing drag inline styles (prevents snap-back replay on swipe handoff)
    syncNavClasses({ instant: !!opts.instant });
    if (state.pendingListSync) {
      flushPendingListSync();
    }
    if (!opts.fromPopstate) commitNavBack(makeNavEntry("list"));
    if (opts.instant) {
      state.activeChatId = null;
      state.lastChatSig = "";
    } else {
      state.closeChatTimer = setTimeout(() => {
        state.closeChatTimer = null;
        if (state.route === "list") {
          state.activeChatId = null;
          state.lastChatSig = "";
        }
      }, 400);
    }
  }

  function openSettings(opts = {}) {
    closeChMenu();
    state.route = "settings";
    syncSettingsUI();
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavForward(makeNavEntry("settings"));
    fetchTokensQuiet();
  }

  function closeSettings(opts = {}) {
    state.route = "list";
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavBack(makeNavEntry("list"));
  }

  function openTokensSubpage(opts = {}) {
    state.route = "tokens";
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavForward(makeNavEntry("tokens"));
    renderTokensList();
    fetchTokensQuiet();
  }

  function syncCredsSaveBtn() {
    const curPass = $("cred-cur-pass")?.value || "";
    const btn = $("cred-save");
    if (!btn) return;
    const ready = curPass.length > 0;
    btn.disabled = !ready;
    btn.classList.toggle("is-idle", !ready);
  }

  function openCredsSubpage(opts = {}) {
    $("cred-user-input").value = state.username || "admin";
    $("cred-cur-pass").value = "";
    $("cred-new-pass").value = "";
    $("cred-err").textContent = "";
    syncCredsSaveBtn();
    state.route = "creds";
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavForward(makeNavEntry("creds"));
  }

  function openFoldersSubpage(from = "settings", expandFolder = "", opts = {}) {
    state.foldersFrom = from;
    if (expandFolder) state.expandedFolder = expandFolder;
    $("fld-back-label").textContent = from === "list" ? "One" : "设置";
    state.route = "folders";
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavForward(makeNavEntry("folders", "", from));
    renderFoldersPage();
    syncFolderCreateBtn();
  }

  function backFromFolders(opts = {}) {
    const targetRoute = state.foldersFrom === "list" ? "list" : "settings";
    state.route = targetRoute;
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavBack(makeNavEntry(targetRoute));
  }

  function backToSettings(opts = {}) {
    state.route = "settings";
    syncNavClasses({ instant: !!opts.instant });
    if (!opts.fromPopstate) commitNavBack(makeNavEntry("settings"));
  }

  window.addEventListener("popstate", (e) => {
    const hs = e.state;
    if (navExpectedPop && hs && hs.app === NAV_APP_TAG && hs.sid === NAV_SESSION_ID && hs.idx === navExpectedPop.idx) {
      const superseded = navExpectedPop.superseded;
      clearExpectedPop();
      if (superseded) {
        const cur = navStack[navStack.length - 1];
        if (cur) {
          try {
            if (superseded === "replace") {
              window.history.replaceState(buildHistoryState(cur, navStack.length - 1), "", navEntryUrl(cur));
            } else {
              window.history.pushState(buildHistoryState(cur, navStack.length - 1), "", navEntryUrl(cur));
            }
          } catch {}
        }
      }
      return;
    }
    clearExpectedPop();

    const p = new URLSearchParams(window.location.search);
    const ch = p.get("channel") || "";
    const view = p.get("view") || "";
    const foldersFrom = (hs && hs.app === NAV_APP_TAG && hs.foldersFrom) ? hs.foldersFrom : "settings";

    if (ch) {
      syncNavStackFromPopstate(makeNavEntry("chat", ch), hs);
      openChat(ch, { fromPopstate: true, instant: true });
    } else if (view === "settings") {
      syncNavStackFromPopstate(makeNavEntry("settings"), hs);
      openSettings({ fromPopstate: true, instant: true });
    } else if (view === "tokens") {
      syncNavStackFromPopstate(makeNavEntry("tokens"), hs);
      openTokensSubpage({ fromPopstate: true, instant: true });
    } else if (view === "creds") {
      syncNavStackFromPopstate(makeNavEntry("creds"), hs);
      openCredsSubpage({ fromPopstate: true, instant: true });
    } else if (view === "folders") {
      syncNavStackFromPopstate(makeNavEntry("folders", "", foldersFrom), hs);
      openFoldersSubpage(foldersFrom, "", { fromPopstate: true, instant: true });
    } else {
      syncNavStackFromPopstate(makeNavEntry("list"), hs);
      if (state.route === "chat") closeChat({ fromPopstate: true, instant: true });
      else {
        state.route = "list";
        syncNavClasses({ instant: true });
      }
    }
  });

  $("open-settings-btn").onclick = () => openSettings();
  $("chat-back-btn").onclick = () => closeChat();
  $("set-back-btn").onclick = () => closeSettings();
  $("open-folders-btn").onclick = () => openFoldersSubpage("settings");
  $("open-tokens-btn").onclick = () => openTokensSubpage();
  $("open-creds-btn").onclick = () => openCredsSubpage();
  $("fld-back-btn").onclick = () => backFromFolders();
  $("tok-back-btn").onclick = () => backToSettings();
  $("cred-back-btn").onclick = () => backToSettings();

  // Global outside-tap closes channel popover
  document.addEventListener("click", (e) => {
    if (!e.target.closest("#ch-menu-pop") && !e.target.closest("#chat-head-av")) closeChMenu();
  });

  // Reusable 60fps iOS right-swipe-back gesture with adaptive left-edge deadzone & seamless handoff
  function bindSwipeBack(pageEl, underlyingEl, isActiveFn, onCloseFn) {
    let active = false, activePid = null, sx = 0, sy = 0, st = 0, dx = 0, locked = null, capturedPid = null;
    const releaseCapture = () => {
      if (capturedPid !== null && pageEl.releasePointerCapture) {
        try { pageEl.releasePointerCapture(capturedPid); } catch {}
      }
      capturedPid = null;
    };
    const abort = () => {
      releaseCapture();
      if (locked === "h") {
        pageEl.classList.remove("dragging");
        underlyingEl.classList.remove("dragging");
        pageEl.style.transform = "";
        underlyingEl.style.transform = "";
        underlyingEl.style.opacity = "";
      }
      active = false; activePid = null; sx = 0; sy = 0; dx = 0; locked = null;
    };
    window.addEventListener("blur", abort);
    window.addEventListener("resize", abort);
    pageEl.addEventListener("touchmove", (e) => {
      if (locked === "h" && e.cancelable) e.preventDefault();
    }, { passive: false });
    pageEl.addEventListener("pointerdown", (e) => {
      if (e.button === 2 || !isActiveFn()) return;
      // Leave screen left edge to native iOS/Safari edge-swipe-back ONLY when a user-initiated
      // in-app history entry exists to return to; on cold-start or notification direct landings
      // (no native back target), handle the full left edge smoothly in JS.
      if (e.pointerType === "touch" && e.clientX < SWIPE_EDGE_DEADZONE_PX && canNativeEdgeSwipeBack()) return;
      if (e.target.closest("[data-hscroll],input,textarea")) return;
      if (e.clientX > 72 && e.target.closest("button,a")) return;
      active = true; activePid = e.pointerId;
      sx = e.clientX; sy = e.clientY; st = Date.now(); dx = 0; locked = null;
    });
    pageEl.addEventListener("pointermove", (e) => {
      if (!active || e.pointerId !== activePid) return;
      const mx = e.clientX - sx, my = e.clientY - sy;
      if (!locked && (Math.abs(mx) > 10 || Math.abs(my) > 10)) {
        locked = mx > 0 && Math.abs(mx) > Math.abs(my) * 1.25 ? "h" : "v";
        if (locked === "h") {
          if (underlyingEl === $("page-list")) flushPendingListSync();
          pageEl.classList.add("dragging");
          underlyingEl.classList.add("dragging");
          if (pageEl.setPointerCapture) {
            try { pageEl.setPointerCapture(e.pointerId); capturedPid = e.pointerId; } catch {}
          }
        }
      }
      if (locked === "h") {
        const w = pageEl.clientWidth || 390;
        dx = Math.max(0, mx);
        const p = Math.min(1, dx / w);
        pageEl.style.transform = `translateX(${dx}px)`;
        underlyingEl.style.transform = `translateX(${-26 * (1 - p)}%)`;
        underlyingEl.style.opacity = String(0.78 + 0.22 * p);
      }
    });
    const finish = (e) => {
      if (!active || (e && e.pointerId !== activePid)) return;
      const wasH = locked === "h";
      const finalDx = dx;
      const elapsed = Math.max(1, Date.now() - st);
      if (wasH) {
        const w = pageEl.clientWidth || 390;
        const v = finalDx / elapsed;
        if (finalDx / w > 0.30 || v > 0.50) {
          // Seamless handoff: keep inline drag transforms intact until onCloseFn switches nav classes,
          // so the page transitions directly from finalDx -> 100% without ever snapping back to 0.
          releaseCapture();
          active = false; activePid = null; sx = 0; sy = 0; dx = 0; locked = null;
          onCloseFn({ fromSwipe: true });
          return;
        }
      }
      abort();
    };
    pageEl.addEventListener("pointerup", finish);
    // System/browser cancellation (e.g., native edge gesture takeover) must only abort, never commit close
    pageEl.addEventListener("pointercancel", (e) => {
      if (!active || (e && e.pointerId !== activePid)) return;
      abort();
    });
  }

  bindSwipeBack($("page-chat"), $("page-list"), () => state.route === "chat", (o) => closeChat(o));
  bindSwipeBack($("page-settings"), $("page-list"), () => state.route === "settings", (o) => closeSettings(o));
  bindSwipeBack($("page-tokens"), $("page-settings"), () => state.route === "tokens", (o) => backToSettings(o));
  bindSwipeBack($("page-creds"), $("page-settings"), () => state.route === "creds", (o) => backToSettings(o));
  bindSwipeBack($("page-folders"), $("page-settings"), () => state.route === "folders" && state.foldersFrom !== "list", (o) => backFromFolders(o));
  bindSwipeBack($("page-folders"), $("page-list"), () => state.route === "folders" && state.foldersFrom === "list", (o) => backFromFolders(o));

  // ===================== IME-SAFE SEARCH BINDING =====================
  const searchInput = $("tg-search-input");
  const searchClear = $("tg-search-clear");
  let isComposing = false;
  const onSearchChange = () => {
    state.searchQuery = searchInput.value;
    searchClear.classList.toggle("show", state.searchQuery.length > 0);
    const chs = buildChannels();
    renderFolderBar(chs);
    renderListRows(chs);
  };
  searchInput.addEventListener("compositionstart", () => { isComposing = true; });
  searchInput.addEventListener("compositionend", () => { isComposing = false; onSearchChange(); });
  searchInput.addEventListener("input", () => { if (!isComposing) onSearchChange(); });
  searchClear.onclick = () => {
    searchInput.value = "";
    state.searchQuery = "";
    searchClear.classList.remove("show");
    const chs = buildChannels();
    renderFolderBar(chs);
    renderListRows(chs);
    searchInput.blur();
  };

  // ===================== SETTINGS UI SYNC & BINDINGS =====================
  function syncSettingsUI() {
    const isDark = resolvedTheme() === "dark";
    document.querySelectorAll("#set-theme-seg button").forEach((b) => b.classList.toggle("active", b.dataset.theme === state.prefs.theme));
    document.querySelectorAll("#set-clamp-seg button").forEach((b) => b.classList.toggle("active", (b.dataset.clamp === "clamp") === state.prefs.clampLong));
    document.querySelectorAll("#set-notif-open-seg button").forEach((b) => b.classList.toggle("active", b.dataset.notifOpen === state.prefs.notifOpen));
    document.querySelectorAll("#set-icon-picker [data-app-icon]").forEach((b) => b.classList.toggle("active", b.dataset.appIcon === state.prefs.appIcon));

    const sw = $("set-pal-swatches");
    if (sw) {
      if (sw.childElementCount !== PALETTES.length) {
        sw.innerHTML = PALETTES.map((p) => {
          const hex = isDark ? p.dark : p.light;
          return `<button type="button" class="swatch ${state.prefs.paletteId === p.id ? "active" : ""}" data-pal="${p.id}" style="background:${hex};" title="${p.name}" aria-label="${p.name}"></button>`;
        }).join("");
        sw.dataset.themeMode = isDark ? "dark" : "light";
      } else {
        const themeChanged = sw.dataset.themeMode !== (isDark ? "dark" : "light");
        if (themeChanged) sw.dataset.themeMode = isDark ? "dark" : "light";
        PALETTES.forEach((p, idx) => {
          const btn = sw.children[idx];
          if (!btn) return;
          btn.classList.toggle("active", state.prefs.paletteId === p.id);
          if (themeChanged) btn.style.background = isDark ? p.dark : p.light;
        });
      }
    }

    const pushBtn = $("push-toggle-btn");
    const pushSub = $("push-status-sub");
    if (pushBtn) {
      const on = android ? android.isPushEnabled() : !!state.currentSubscription;
      pushBtn.classList.toggle("on", on);
      pushBtn.setAttribute("aria-checked", on ? "true" : "false");
      if (pushSub) pushSub.textContent = on ? (android ? "已开启（常驻通知）" : "已开启") : "未开启";
    }

    const unread = totalUnread(buildChannels());
    const markAllBtn = $("set-mark-all-btn");
    if (markAllBtn) {
      markAllBtn.style.display = unread > 0 ? "flex" : "none";
      $("set-unread-sub").textContent = `${unread} 条`;
    }

    const fldSub = $("set-folders-count");
    if (fldSub) fldSub.textContent = state.folders.length ? `${state.folders.length} 个` : "";
    const tokSub = $("set-tokens-count");
    if (tokSub) tokSub.textContent = state.pushTokensLoaded ? `${state.pushTokens.length} 枚` : "";
    const uSub = $("set-username-sub");
    if (uSub) uSub.textContent = state.username || "admin";
  }

  $("set-theme-seg").onclick = (e) => {
    const b = e.target.closest("[data-theme]");
    if (!b) return;
    state.prefs.theme = b.dataset.theme;
    savePrefs();
    applyThemeAndPalette();
  };
  $("set-clamp-seg").onclick = (e) => {
    const b = e.target.closest("[data-clamp]");
    if (!b) return;
    state.prefs.clampLong = b.dataset.clamp === "clamp";
    savePrefs();
    syncSettingsUI();
    if (state.activeChatId) renderChatRoom(buildChannels(), false);
  };
  $("set-notif-open-seg").onclick = (e) => {
    const b = e.target.closest("[data-notif-open]");
    if (!b) return;
    state.prefs.notifOpen = b.dataset.notifOpen === "list" ? "list" : "chat";
    savePrefs();
    syncSettingsUI();
  };
  $("set-pal-swatches").onclick = (e) => {
    const b = e.target.closest("[data-pal]");
    if (!b) return;
    state.prefs.paletteId = b.dataset.pal;
    savePrefs();
    applyThemeAndPalette();
  };
  $("set-icon-picker").onclick = (e) => {
    const b = e.target.closest("[data-app-icon]");
    if (!b) return;
    state.prefs.appIcon = b.dataset.appIcon;
    savePrefs();
    const u = new URL(window.location.href);
    if (state.prefs.appIcon === "whitepup") u.searchParams.set("icon", "whitepup");
    else u.searchParams.delete("icon");
    window.history.replaceState(window.history.state || {}, "", u.toString());
    applyThemeAndPalette();
  };
  $("send-test-btn").onclick = () => sendTestPush();
  $("set-mark-all-btn").onclick = () => markChannelRead("");

  // ===================== DIALOG LIFECYCLE, GHOST-CLICK GUARD & iOS VISUAL VIEWPORT =====================
  const DIALOG_IDS = ["avatar-dlg", "msg-ctx-dlg", "confirm-dlg", "rename-dlg", "folder-ctx-dlg"];
  function syncDialogInertState() {
    const anyOpen = DIALOG_IDS.some((id) => $(id)?.classList.contains("open"));
    const shell = $("app-shell");
    if (shell) shell.inert = anyOpen;
    const authGate = $("auth-gate");
    if (authGate) authGate.inert = anyOpen || !authGate.classList.contains("open");
    for (const id of DIALOG_IDS) {
      const el = $(id);
      if (el) el.inert = !el.classList.contains("open");
    }
  }

  function pinViewportTopIfDialogOpen() {
    if (DIALOG_IDS.some((id) => $(id)?.classList.contains("open")) && window.scrollY !== 0) {
      window.scrollTo(0, 0);
    }
  }

  function syncDialogVisualViewport() {
    const root = document.documentElement;
    const vv = window.visualViewport;
    if (!vv) return;
    pinViewportTopIfDialogOpen();
    const hasKeyboardOrShift = (window.innerHeight - vv.height > 80) || vv.offsetTop > 1;
    if (hasKeyboardOrShift) {
      root.style.setProperty("--vv-top", `${Math.max(0, Math.round(vv.offsetTop))}px`);
      root.style.setProperty("--vv-height", `${Math.max(180, Math.round(vv.height))}px`);
    } else {
      root.style.removeProperty("--vv-top");
      root.style.removeProperty("--vv-height");
      if (window.scrollY !== 0) window.scrollTo(0, 0);
    }
  }
  if (window.visualViewport) {
    window.visualViewport.addEventListener("resize", syncDialogVisualViewport);
    window.visualViewport.addEventListener("scroll", syncDialogVisualViewport);
  }
  window.addEventListener("scroll", pinViewportTopIfDialogOpen, { passive: true });

  function openDialogLayer(dlg, { fromLongPress = false } = {}) {
    if (!dlg) return;
    closeChMenu();
    dlg.__openedAt = performance.now();
    dlg.__guardMs = fromLongPress ? 420 : 120;
    dlg.__backdropDown = false;
    dlg.inert = false;
    dlg.classList.add("open");
    syncDialogInertState();
    syncDialogVisualViewport();
  }

  function closeDialogLayer(dlg) {
    if (!dlg) return;
    const ae = document.activeElement;
    if (ae && dlg.contains(ae) && typeof ae.blur === "function") ae.blur();
    dlg.__backdropDown = false;
    dlg.classList.remove("open");
    syncDialogInertState();
    requestAnimationFrame(() => {
      if (window.scrollY !== 0) window.scrollTo(0, 0);
      syncDialogVisualViewport();
    });
  }

  function bindDialogBackdropClose(dlg, closeFn) {
    if (!dlg) return;
    dlg.addEventListener("pointerdown", (e) => {
      const elapsed = performance.now() - (dlg.__openedAt || 0);
      dlg.__backdropDown = e.target === dlg && elapsed >= (dlg.__guardMs || 120);
    });
    dlg.addEventListener("click", (e) => {
      const elapsed = performance.now() - (dlg.__openedAt || 0);
      const allowSynthetic = !e.isTrusted && e.target === dlg;
      const allowPointer = dlg.__backdropDown && e.target === dlg && elapsed >= (dlg.__guardMs || 120);
      dlg.__backdropDown = false;
      if (allowSynthetic || allowPointer) closeFn();
    });
  }

  // ===================== CUSTOM FOLDERS, RENAME & ACTIVE FOLDER MENU =====================
  function closeFolderCtx() {
    closeDialogLayer($("folder-ctx-dlg"));
  }
  bindDialogBackdropClose($("folder-ctx-dlg"), closeFolderCtx);

  function openActiveFolderMenu(fid, anchorEl, opts = {}) {
    const allChs = buildChannels();
    const isCustom = fid !== "all" && fid !== "unread";
    const viewChs = filterChannels(allChs, fid);
    const viewUnread = viewChs.reduce((s, c) => s + (c.muted ? 0 : c.unread), 0);
    const items = [];

    if (viewUnread > 0) {
      items.push(`
        <button type="button" class="ctx-item active" data-fctx="mark-read">
          <span>${isCustom ? `本分组已读 (${viewUnread})` : `全部标为已读 (${viewUnread})`}</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M18 6 7 17l-5-5"/><path d="m22 10-7.5 7.5L13 16"/></svg>
        </button>
      `);
    } else {
      items.push(`
        <button type="button" class="ctx-item is-disabled" disabled>
          <span>${isCustom ? "本分组已读" : "全部已读"}</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M18 6 7 17l-5-5"/><path d="m22 10-7.5 7.5L13 16"/></svg>
        </button>
      `);
    }
    if (isCustom) {
      items.push(`
        <button type="button" class="ctx-item" data-fctx="assign">
          <span>分配频道</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>
        </button>
        <button type="button" class="ctx-item" data-fctx="rename">
          <span>重命名分组</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>
        </button>
        <button type="button" class="ctx-item danger" data-fctx="delete">
          <span>删除分组</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6h18"/><path d="M8 6V4h8v2"/><path d="M19 6l-1 14H6L5 6"/></svg>
        </button>
      `);
    } else {
      items.push(`
        <button type="button" class="ctx-item" data-fctx="new-folder">
          <span>新建分组</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round"><path d="M12 5v14"/><path d="M5 12h14"/></svg>
        </button>
        <button type="button" class="ctx-item" data-fctx="manage-folders">
          <span>管理分组</span>
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>
        </button>
      `);
    }

    const dlg = $("folder-ctx-dlg");
    const card = $("folder-ctx-card");
    card.innerHTML = items.join("");
    card.querySelectorAll("[data-fctx]").forEach((btn) => {
      btn.onclick = async () => {
        const act = btn.dataset.fctx;
        closeFolderCtx();
        if (act === "mark-read") {
          await markFolderRead(fid);
        } else if (act === "assign") {
          openFoldersSubpage("list", fid);
        } else if (act === "rename") {
          openRenameDialog({ mode: "folder-rename", id: fid, cur: fid });
        } else if (act === "delete") {
          await deleteFolderByName(fid);
        } else if (act === "new-folder") {
          openRenameDialog({ mode: "folder-create", id: "", cur: "" });
        } else if (act === "manage-folders") {
          openFoldersSubpage("list");
        }
      };
    });
    if (anchorEl && anchorEl.getBoundingClientRect) {
      const rect = anchorEl.getBoundingClientRect();
      const shell = document.querySelector(".app-shell");
      const bounds = shell ? shell.getBoundingClientRect() : { left: 0, right: window.innerWidth };
      const menuW = 212;
      const minLeft = bounds.left + 12;
      const maxLeft = bounds.right - menuW - 12;
      const left = Math.max(minLeft, Math.min(maxLeft, rect.left - 4));
      const top = rect.bottom + 6;
      const originX = Math.max(14, Math.min(menuW - 14, Math.round(rect.left + rect.width / 2 - left)));
      dlg.classList.add("anchored");
      card.style.left = `${Math.round(left)}px`;
      card.style.top = `${Math.round(top)}px`;
      card.style.transformOrigin = `${originX}px top`;
    } else {
      dlg.classList.remove("anchored");
      card.style.left = "";
      card.style.top = "";
      card.style.transformOrigin = "";
    }
    openDialogLayer(dlg, { fromLongPress: !!opts.fromLongPress });
  }

  function openChannelFolderPicker(chId) {
    const ch = buildChannels().find((c) => c.id === chId);
    const curFolder = ch ? ch.folder : "";
    const dlg = $("folder-ctx-dlg");
    const card = $("folder-ctx-card");
    dlg.classList.remove("anchored");
    card.style.left = "";
    card.style.top = "";
    card.style.transformOrigin = "";
    const checkSvg = `<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M20 6 9 17l-5-5"/></svg>`;
    const rows = [
      `<button type="button" class="ctx-item ${!curFolder ? "active" : ""}" data-pick-folder=""><span>未分组</span>${!curFolder ? checkSvg : ""}</button>`,
      ...state.folders.map((fname) => `
        <button type="button" class="ctx-item ${curFolder === fname ? "active" : ""}" data-pick-folder="${esc(fname)}">
          <span>${esc(fname)}</span>${curFolder === fname ? checkSvg : ""}
        </button>
      `),
      `<button type="button" class="ctx-item" data-pick-new="1"><span>+ 新建分组并移入</span></button>`
    ];
    card.innerHTML = `<div class="ctx-title">移至分组</div>${rows.join("")}`;
    card.querySelectorAll("[data-pick-folder]").forEach((btn) => {
      btn.onclick = () => {
        const target = btn.dataset.pickFolder;
        closeFolderCtx();
        setChannelFolder(chId, target);
      };
    });
    const newBtn = card.querySelector("[data-pick-new]");
    if (newBtn) {
      newBtn.onclick = () => {
        closeFolderCtx();
        openRenameDialog({ mode: "folder-create-assign", id: chId, cur: "" });
      };
    }
    openDialogLayer(dlg);
  }

  async function clearChannelMessages(chId) {
    try {
      await api(`/api/messages?channel=${encodeURIComponent(chId)}`, { method: "DELETE" });
      state.messages = state.messages.filter((m) => ((m.group || "").trim() || "默认频道") !== chId);
      if (state.activeChatId === chId && state.route === "chat") {
        closeChat();
      }
      saveCache();
      render();
    } catch (err) {
      showToast(err.message || "清空失败");
    }
  }

  function openChannelRowMenu(chId, opts = {}) {
    cancelAnyRowLp();
    const ch = buildChannels().find((c) => c.id === chId);
    if (!ch) return;
    const dlg = $("folder-ctx-dlg");
    const card = $("folder-ctx-card");
    dlg.classList.remove("anchored");
    card.style.left = "";
    card.style.top = "";
    card.style.transformOrigin = "";
    card.innerHTML = `<div class="ctx-title">${esc(ch.name)}</div>${buildChannelMenuMarkup(ch, { itemClass: "ctx-item", includeRead: true })}`;
    bindChannelMenuHandlers(card, ch, closeFolderCtx);
    openDialogLayer(dlg, { fromLongPress: !!opts.fromLongPress });
  }

  function syncRenameSaveBtn() {
    const t = state.renameTarget;
    const btn = $("rename-save-btn");
    const inp = $("rename-input");
    if (!btn || !inp) return;
    if (!t) {
      btn.disabled = true;
      btn.classList.add("is-idle");
      return;
    }
    const val = inp.value.trim();
    let ready = true;
    if (t.mode === "folder-create" || t.mode === "folder-create-assign") {
      ready = val.length > 0;
    } else if (t.mode === "folder-rename") {
      ready = val.length > 0 && val !== t.id;
    } else if (t.mode === "channel") {
      ready = val !== (t.cur || "").trim();
    }
    btn.disabled = !ready;
    btn.classList.toggle("is-idle", !ready);
  }

  function closeRenameDialog() {
    closeDialogLayer($("rename-dlg"));
    state.renameTarget = null;
  }
  function openRenameDialog(target) {
    state.renameTarget = target;
    const titleEl = $("rename-dlg-title");
    const idPill = $("rename-id-pill");
    const inp = $("rename-input");
    if (target.mode === "channel") {
      titleEl.textContent = "重命名频道";
      idPill.textContent = `频道 ID：${target.id}`;
      idPill.style.display = "inline-flex";
      inp.placeholder = "备注名称（留空恢复原 ID）";
      inp.maxLength = 32;
    } else if (target.mode === "folder-rename") {
      titleEl.textContent = "重命名分组";
      idPill.style.display = "none";
      inp.placeholder = "新分组名称";
      inp.maxLength = 16;
    } else {
      titleEl.textContent = target.mode === "folder-create-assign" ? "新建分组并移入" : "新建分组";
      idPill.style.display = "none";
      inp.placeholder = "分组名称";
      inp.maxLength = 16;
    }
    inp.value = target.cur || "";
    syncRenameSaveBtn();
    openDialogLayer($("rename-dlg"));
    try { inp.focus({ preventScroll: true }); } catch { inp.focus(); }
    for (const ms of [0, 80, 220, 380]) {
      setTimeout(() => {
        if ($("rename-dlg")?.classList.contains("open")) {
          if (window.scrollY !== 0) window.scrollTo(0, 0);
          syncDialogVisualViewport();
        }
      }, ms);
    }
  }

  let renameSubmitting = false;
  async function submitRenameDialog() {
    const t = state.renameTarget;
    if (!t || renameSubmitting) return;
    const val = $("rename-input").value.trim();
    const saveBtn = $("rename-save-btn");
    if (t.mode === "channel") {
      closeRenameDialog();
      await saveChannelDisplayName(t.id, val);
    } else if (t.mode === "folder-rename") {
      if (!val || val === t.id) { closeRenameDialog(); return; }
      renameSubmitting = true;
      if (saveBtn) saveBtn.disabled = true;
      try {
        const res = await api("/api/folders", { method: "PUT", json: { old_name: t.id, new_name: val } });
        if (Array.isArray(res.folders)) state.folders = res.folders;
        if (res.channel_meta) state.channelMeta = res.channel_meta;
        if (state.folder === t.id) setActiveFolder(val);
        if (state.expandedFolder === t.id) state.expandedFolder = val;
        saveCache();
        closeRenameDialog();
        render();
        if (state.route === "folders") renderFoldersPage();
      } catch (err) {
        showToast(err.message || "重命名失败");
      } finally {
        renameSubmitting = false;
        syncRenameSaveBtn();
      }
    } else if (t.mode === "folder-create" || t.mode === "folder-create-assign") {
      if (!val) return;
      renameSubmitting = true;
      if (saveBtn) saveBtn.disabled = true;
      try {
        const res = await api("/api/folders", { method: "POST", json: { name: val } });
        if (Array.isArray(res.folders)) state.folders = res.folders;
        saveCache();
        closeRenameDialog();
        if (t.mode === "folder-create-assign" && t.id) {
          await setChannelFolder(t.id, val);
        } else {
          render();
          if (state.route === "folders") renderFoldersPage();
        }
      } catch (err) {
        showToast(err.message || "创建失败");
      } finally {
        renameSubmitting = false;
        syncRenameSaveBtn();
      }
    }
  }

  $("rename-dlg-x").onclick = closeRenameDialog;
  $("rename-cancel-btn").onclick = closeRenameDialog;
  bindDialogBackdropClose($("rename-dlg"), closeRenameDialog);
  $("rename-save-btn").onclick = submitRenameDialog;
  $("rename-input").addEventListener("input", syncRenameSaveBtn);
  $("rename-input").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); submitRenameDialog(); } });

  async function deleteFolderByName(name) {
    try {
      const res = await api(`/api/folders/${encodeURIComponent(name)}`, { method: "DELETE" });
      if (Array.isArray(res.folders)) state.folders = res.folders;
      if (res.channel_meta) state.channelMeta = res.channel_meta;
      if (state.folder === name) setActiveFolder("all");
      if (state.expandedFolder === name) state.expandedFolder = "";
      saveCache();
      render();
      if (state.route === "folders") renderFoldersPage();
    } catch (err) {
      showToast(err.message || "删除失败");
    }
  }

  function syncFolderCreateBtn() {
    const inp = $("fld-name-input");
    const btn = $("fld-create-btn");
    if (inp && btn) btn.classList.toggle("is-idle", !inp.value.trim());
  }

  function renderFoldersPage() {
    const el = $("fld-list");
    if (!el) return;
    const allChs = buildChannels();
    if (!state.folders.length) {
      el.innerHTML = `<div class="fld-empty"><svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" style="opacity:0.55;"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg><span>暂无自定义分组</span></div>`;
      return;
    }
    const checkSvg = `<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3.2" stroke-linecap="round"><path d="M20 6 9 17l-5-5"/></svg>`;
    el.innerHTML = state.folders.map((fname) => {
      const members = allChs.filter((c) => c.folder === fname);
      const expanded = state.expandedFolder === fname;
      return `
        <div class="ios-group">
          <div class="fld-card-head">
            <div class="fld-card-left" data-fld-toggle="${esc(fname)}">
              <span class="fld-card-name">${esc(fname)}</span>
              <span class="fld-card-cnt">${members.length} 个频道</span>
            </div>
            <div class="fld-card-acts">
              <button type="button" class="fld-mini-btn" data-fld-toggle="${esc(fname)}">${expanded ? "收起" : "分配"}</button>
              <button type="button" class="fld-mini-btn" data-fld-ren="${esc(fname)}">改名</button>
              <button type="button" class="fld-mini-btn danger" data-fld-del="${esc(fname)}">删除</button>
            </div>
          </div>
          ${expanded ? `
            <div class="fld-ch-list">
              ${allChs.length ? allChs.map((c) => {
                const inFld = c.folder === fname;
                return `
                  <button type="button" class="fld-ch-row" data-fld-assign="${esc(fname)}" data-ch-id="${esc(c.id)}">
                    <span class="fld-ch-info">
                      <span class="fld-ch-name">${esc(c.name)}</span>
                      ${c.hasAlias ? `<span class="fld-ch-id">ID: ${esc(c.id)}</span>` : ""}
                    </span>
                    <span class="fld-check ${inFld ? "on" : ""}">${checkSvg}</span>
                  </button>
                `;
              }).join("") : `<div class="fld-empty compact">暂无频道</div>`}
            </div>
          ` : ""}
        </div>
      `;
    }).join("");

    el.querySelectorAll("[data-fld-toggle]").forEach((btn) => {
      btn.onclick = () => {
        const f = btn.dataset.fldToggle;
        state.expandedFolder = state.expandedFolder === f ? "" : f;
        renderFoldersPage();
      };
    });
    el.querySelectorAll("[data-fld-ren]").forEach((btn) => {
      btn.onclick = () => openRenameDialog({ mode: "folder-rename", id: btn.dataset.fldRen, cur: btn.dataset.fldRen });
    });
    el.querySelectorAll("[data-fld-del]").forEach((btn) => {
      btn.onclick = () => {
        if (btn.dataset.armed !== "1") {
          btn.dataset.armed = "1";
          btn.textContent = "确认";
          setTimeout(() => { if (btn.isConnected && btn.dataset.armed === "1") { btn.dataset.armed = "0"; btn.textContent = "删除"; } }, 2600);
          return;
        }
        deleteFolderByName(btn.dataset.fldDel);
      };
    });
    el.querySelectorAll("[data-fld-assign]").forEach((btn) => {
      btn.onclick = () => {
        const fname = btn.dataset.fldAssign;
        const chId = btn.dataset.chId;
        const cur = (state.channelMeta[chId] || {}).folder || "";
        setChannelFolder(chId, cur === fname ? "" : fname);
      };
    });
  }

  $("fld-create-btn").onclick = async () => {
    const inp = $("fld-name-input");
    const name = inp.value.trim();
    if (!name) { inp.focus(); return; }
    try {
      const res = await api("/api/folders", { method: "POST", json: { name } });
      if (Array.isArray(res.folders)) state.folders = res.folders;
      inp.value = "";
      syncFolderCreateBtn();
      state.expandedFolder = name;
      saveCache();
      render();
      renderFoldersPage();
    } catch (err) {
      showToast(err.message || "新建分组失败");
    }
  };
  $("fld-name-input").addEventListener("input", syncFolderCreateBtn);
  $("fld-name-input").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); $("fld-create-btn").click(); } });

  // ===================== PUSH TOKENS SUBPAGE =====================
  function renderTokensList() {
    const el = $("tok-list");
    if (!el) return;
    if (!state.pushTokens.length) {
      el.innerHTML = `<div style="text-align:center;color:var(--text-3);padding:24px 14px;font-size:13.5px;">暂无推送令牌</div>`;
      return;
    }
    el.innerHTML = state.pushTokens.map((t) => `
      <div class="tok-item">
        <div class="tok-top">
          <span class="tok-name">${esc(t.name)}</span>
          <span class="tok-time">${esc(formatTime(t.last_used_at || t.created_at))}</span>
        </div>
        <div class="tok-code">${esc(middleEllipsis(t.token, 12, 6))}</div>
        <div class="tok-acts">
          <button type="button" class="tok-act-btn primary" data-copy-url-tok="${esc(t.token)}" data-copy-url-name="${esc(t.name)}">复制推送地址</button>
          <button type="button" class="tok-act-btn" data-copy-raw-tok="${esc(t.token)}">复制令牌</button>
          <button type="button" class="tok-act-btn danger" data-del-tok="${esc(t.id)}">删除</button>
        </div>
      </div>
    `).join("");

    el.querySelectorAll("[data-copy-raw-tok]").forEach((b) => {
      b.onclick = () => copyText(b.dataset.copyRawTok, "已复制令牌");
    });
    el.querySelectorAll("[data-copy-url-tok]").forEach((b) => {
      b.onclick = () => {
        const tName = (b.dataset.copyUrlName || "").trim();
        const suffix = tName && tName !== "默认令牌" ? "" : "?group=默认频道";
        copyText(`${window.location.origin}/push/${b.dataset.copyUrlTok}/标题/内容${suffix}`, "已复制推送地址");
      };
    });
    el.querySelectorAll("[data-del-tok]").forEach((b) => {
      b.onclick = async () => {
        if (!b.classList.contains("arm")) {
          el.querySelectorAll(".tok-act-btn.danger.arm").forEach((o) => { o.classList.remove("arm"); o.textContent = "删除"; });
          b.classList.add("arm");
          b.textContent = "确认删除";
          setTimeout(() => { if (b.isConnected && b.classList.contains("arm")) { b.classList.remove("arm"); b.textContent = "删除"; } }, 2800);
          return;
        }
        try {
          const res = await api(`/api/tokens/${encodeURIComponent(b.dataset.delTok)}`, { method: "DELETE" });
          state.pushTokens = Array.isArray(res.tokens) ? res.tokens : [];
          syncSettingsUI();
          renderTokensList();
        } catch (err) {
          showToast("删除失败：" + err.message);
        }
      };
    });
  }

  $("tok-create-btn").onclick = async () => {
    const input = $("tok-name-input");
    const btn = $("tok-create-btn");
    btn.disabled = true;
    try {
      const res = await api("/api/tokens", { method: "POST", json: { name: input.value.trim() } });
      input.value = "";
      state.pushTokens = Array.isArray(res.tokens) ? res.tokens : [];
      state.pushTokensLoaded = true;
      syncSettingsUI();
      renderTokensList();
      if (res.token?.token) copyText(res.token.token, "已生成并复制新令牌");
    } catch (err) {
      showToast("生成失败：" + err.message);
    } finally {
      btn.disabled = false;
    }
  };

  $("tok-name-input").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); $("tok-create-btn").click(); } });
  $("cred-cur-pass").addEventListener("input", syncCredsSaveBtn);

  // ===================== ACCOUNT & CREDENTIALS SUBPAGE =====================
  $("creds-form").onsubmit = async (e) => {
    e.preventDefault();
    if (!$("cred-cur-pass").value) return;
    const btn = $("cred-save");
    btn.disabled = true;
    $("cred-err").textContent = "";
    try {
      const res = await api("/api/auth/credentials", {
        method: "POST",
        json: {
          current_password: $("cred-cur-pass").value,
          new_username: $("cred-user-input").value.trim(),
          new_password: $("cred-new-pass").value
        }
      });
      state.username = res.username || state.username;
      syncSettingsUI();
      backToSettings();
      showToast("账号密码已更新");
    } catch (err) {
      $("cred-err").textContent = err.message || "修改失败";
    } finally {
      syncCredsSaveBtn();
    }
  };

  function findMessageByApprovalId(approvalId) {
    return state.messages.find((m) => m && m.approval && m.approval.id === approvalId) || null;
  }

  function applyUpdatedApproval(updatedApproval) {
    if (!updatedApproval || !updatedApproval.id) return false;
    let changed = false;
    for (const m of state.messages) {
      if (m && (m.approval_id === updatedApproval.id || (m.approval && m.approval.id === updatedApproval.id))) {
        m.approval_id = updatedApproval.id;
        m.approval = updatedApproval;
        changed = true;
      }
    }
    if (changed) {
      saveCache();
      render();
    }
    return changed;
  }

  function buildApprovalConfirmBody(msg, ap, opt) {
    if (ap.confirm_body) return ap.confirm_body;
    const parts = [];
    if (msg && msg.title) parts.push(msg.title);
    if (msg && Array.isArray(msg.kv) && msg.kv.length) {
      const kvText = msg.kv
        .filter((p) => Array.isArray(p) && p[0] && p[1])
        .slice(0, 3)
        .map((p) => `${p[0]} ${p[1]}`)
        .join(" · ");
      if (kvText) parts.push(kvText);
    }
    if (parts.length) return `${parts.join("\n")}\n确认执行「${opt.label}」？`;
    return `确认执行「${opt.label}」？提交后不可撤销。`;
  }

  async function submitApprovalDecision(approvalId, optionId) {
    if (!approvalId || !optionId || submittingApprovals.has(approvalId)) return;
    submittingApprovals.set(approvalId, optionId);
    render();
    try {
      const res = await api(`/api/approvals/${encodeURIComponent(approvalId)}/decide`, {
        method: "POST",
        json: { decision: optionId }
      });
      submittingApprovals.delete(approvalId);
      if (res && res.approval) {
        applyUpdatedApproval(res.approval);
        showToast(formatDecidedLabel(res.approval));
      } else {
        await fetchMessages(true, { force: true });
      }
    } catch (err) {
      submittingApprovals.delete(approvalId);
      if (err && err.data && err.data.approval) {
        applyUpdatedApproval(err.data.approval);
      } else {
        render();
      }
      if (err && err.data && err.data.code === "expired") {
        showToast("该审批已过期");
      } else if (err && err.data && err.data.code === "already_decided") {
        showToast("该审批已在其他设备处理");
      } else if (err && err.message !== "unauthorized") {
        showToast(err.message || "提交审批失败");
      }
    }
  }

  function handleApprovalButtonClick(approvalId, optionId) {
    if (submittingApprovals.has(approvalId)) return;
    const msg = findMessageByApprovalId(approvalId);
    const ap = msg && msg.approval;
    if (!ap) return;
    if (effectiveApprovalStatus(ap) !== "pending") {
      render();
      showToast("该审批已结束");
      return;
    }
    const opt = (Array.isArray(ap.options) ? ap.options : []).find((o) => o && o.id === optionId);
    if (!opt) return;

    const needsConfirm = !!opt.confirm;
    if (!needsConfirm) {
      submitApprovalDecision(approvalId, optionId);
      return;
    }
    openConfirmDialog({
      title: ap.confirm_title || `确认${opt.label}`,
      body: buildApprovalConfirmBody(msg, ap, opt),
      okText: opt.label,
      okDanger: opt.style === "danger",
      onConfirm: () => submitApprovalDecision(approvalId, optionId)
    });
  }

  function hasPendingApproval() {
    const now = Date.now();
    return state.messages.some((m) => m && m.approval && effectiveApprovalStatus(m.approval, now) === "pending");
  }

  function tickApprovalCountdowns() {
    if (document.hidden || !state.authReady) return;
    const nodes = document.querySelectorAll("[data-appr-countdown]");
    if (!nodes.length) return;
    const now = Date.now();
    let anyJustExpired = false;
    nodes.forEach((el) => {
      const expStr = el.dataset.expiresAt || "";
      const exp = Date.parse(expStr);
      if (!Number.isFinite(exp)) return;
      const remSec = (exp - now) / 1000;
      if (remSec <= 0) {
        anyJustExpired = true;
        if (el.textContent !== "00:00") el.textContent = "00:00";
        el.classList.add("is-urgent");
      } else {
        const nextText = formatCountdownSec(remSec);
        if (el.textContent !== nextText) el.textContent = nextText;
        el.classList.toggle("is-urgent", remSec <= 30);
      }
    });
    if (anyJustExpired) {
      render();
      fetchMessages(true);
    }
  }

  // ===================== MASKLESS CONFIRM & CONTEXT DIALOGS =====================
  let confirmDialogAction = null;
  function closeConfirmDlg() {
    closeDialogLayer($("confirm-dlg"));
    confirmDialogAction = null;
  }
  function openConfirmDialog({ title, body, okText = "确认", okDanger = true, onConfirm }) {
    $("confirm-dlg-title").textContent = title || "确认操作";
    $("confirm-dlg-body").textContent = body || "";
    const okBtn = $("confirm-ok-btn");
    okBtn.textContent = okText;
    okBtn.classList.toggle("danger", !!okDanger);
    okBtn.classList.toggle("primary", !okDanger);
    confirmDialogAction = typeof onConfirm === "function" ? onConfirm : null;
    openDialogLayer($("confirm-dlg"));
  }
  async function performLogout() {
    try {
      await api("/api/auth/logout", { method: "POST", skipAuthRedirect: true });
    } catch (err) {
      showToast(err?.message || "退出登录失败，请稍后重试");
      return;
    }
    android?.onAuthStateChanged(false);
    state.authReady = false;
    state.sessionToken = "";
    state.messages = [];
    state.route = "list";
    state.activeChatId = null;
    saveStoredSession("", "");
    localStorage.removeItem(CACHE_KEY);
    syncNavClasses();
    syncUrl(false);
    showAuthGate("");
  }
  $("logout-ask-btn").onclick = () => openConfirmDialog({
    title: "退出登录",
    body: "退出后需要重新输入用户名和密码登录当前设备。",
    okText: "退出登录",
    okDanger: true,
    onConfirm: performLogout
  });
  $("confirm-cancel-btn").onclick = closeConfirmDlg;
  bindDialogBackdropClose($("confirm-dlg"), closeConfirmDlg);
  $("confirm-ok-btn").onclick = async () => {
    const fn = confirmDialogAction;
    closeConfirmDlg();
    if (fn) await fn();
  };

  function openMsgContextMenu(msgId, opts = {}) {
    state.ctxMsgId = msgId;
    const dlg = $("msg-ctx-dlg");
    const card = dlg?.querySelector(".ctx-card");
    if (dlg && card && typeof opts.x === "number" && typeof opts.y === "number") {
      const shell = document.querySelector(".app-shell");
      const bounds = shell ? shell.getBoundingClientRect() : { left: 0, right: window.innerWidth, top: 0, bottom: window.innerHeight };
      const menuW = 212;
      const menuH = card.offsetHeight || 104;
      const minLeft = bounds.left + 12;
      const maxLeft = Math.max(minLeft, bounds.right - menuW - 12);
      const left = Math.max(minLeft, Math.min(maxLeft, opts.x - menuW / 2));
      const topSafe = bounds.top + 64;
      const bottomSafe = bounds.bottom - 16;
      const placeAbove = opts.y - menuH - 12 >= topSafe;
      const rawTop = placeAbove ? (opts.y - menuH - 12) : (opts.y + 12);
      const top = Math.max(bounds.top + 12, Math.min(bottomSafe - menuH, rawTop));
      const originX = Math.max(16, Math.min(menuW - 16, Math.round(opts.x - left)));
      dlg.classList.add("anchored");
      card.style.left = `${Math.round(left)}px`;
      card.style.top = `${Math.round(top)}px`;
      card.style.transformOrigin = `${originX}px ${placeAbove ? "bottom" : "top"}`;
    } else if (dlg && card) {
      dlg.classList.remove("anchored");
      card.style.left = "";
      card.style.top = "";
      card.style.transformOrigin = "";
    }
    openDialogLayer(dlg, { fromLongPress: !!opts.fromLongPress });
  }
  const closeMsgCtx = () => {
    closeDialogLayer($("msg-ctx-dlg"));
    state.ctxMsgId = null;
  };
  bindDialogBackdropClose($("msg-ctx-dlg"), closeMsgCtx);
  $("ctx-copy-btn").onclick = () => {
    const m = state.messages.find((x) => x.id === state.ctxMsgId);
    closeMsgCtx();
    if (m) copyText([m.title, m.body].filter(Boolean).join("\n"), "已复制消息文本");
  };
  $("ctx-del-btn").onclick = () => {
    const id = state.ctxMsgId;
    closeMsgCtx();
    if (id) deleteMessageById(id);
  };

  // ===================== CHANNEL AVATAR DIALOG =====================
  function openAvatarDialog(chId) {
    closeChMenu();
    const meta = state.channelMeta[chId] || {};
    const ch = buildChannels().find((c) => c.id === chId);
    const label = ch ? ch.name : chId;
    state.avEditChannel = chId;
    state.avDraft = {
      url: meta.avatar_url || "",
      gradIndex: typeof meta.grad_index === "number" ? meta.grad_index : defaultGradIdx(chId)
    };
    $("av-dlg-title").textContent = `设置「${label}」头像`;
    $("av-url-input").value = state.avDraft.url;
    renderAvatarDialogPreview();
    openDialogLayer($("avatar-dlg"));
  }

  function renderAvatarDialogPreview() {
    const chName = state.avEditChannel || "One";
    const fake = { id: chName, name: chName, letter: channelLetter(chName), avatarUrl: state.avDraft.url, gradIndex: state.avDraft.gradIndex };
    $("av-dlg-preview").innerHTML = renderAvatar(fake, "av-56", false);
    const hasCustomUrl = !!state.avDraft.url.trim();
    const isDefault = !hasCustomUrl && state.avDraft.gradIndex === defaultGradIdx(chName);
    $("av-reset-btn").classList.toggle("muted", isDefault);
    $("av-swatches").innerHTML = AVATAR_GRADS.map((g) => `<button type="button" class="swatch ${!hasCustomUrl && state.avDraft.gradIndex === g.id ? "active" : ""}" data-grad="${g.id}" style="background:${g.css};" title="${g.name}" aria-label="${g.name}"></button>`).join("");
    $("av-swatches").querySelectorAll("[data-grad]").forEach((b) => {
      b.onclick = () => {
        state.avDraft.url = "";
        state.avDraft.gradIndex = Number(b.dataset.grad);
        $("av-url-input").value = "";
        renderAvatarDialogPreview();
      };
    });
  }

  $("av-url-input").oninput = (e) => { state.avDraft.url = e.target.value.trim(); renderAvatarDialogPreview(); };
  $("av-url-input").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); $("av-save-btn").click(); } });
  $("av-file-input").onchange = async (e) => {
    const f = e.target.files?.[0];
    if (!f) return;
    try {
      const fd = new FormData();
      fd.append("file", f);
      const res = await api("/api/upload", { method: "POST", body: fd });
      if (res.url) {
        state.avDraft.url = res.url;
        $("av-url-input").value = res.url;
        renderAvatarDialogPreview();
      }
    } catch (err) {
      showToast("上传失败：" + err.message);
    } finally {
      e.target.value = "";
    }
  };
  $("av-reset-btn").onclick = () => {
    state.avDraft.url = "";
    state.avDraft.gradIndex = defaultGradIdx(state.avEditChannel || "One");
    $("av-url-input").value = "";
    renderAvatarDialogPreview();
  };
  const closeAvDlg = () => closeDialogLayer($("avatar-dlg"));
  $("av-dlg-x").onclick = closeAvDlg;
  $("av-cancel-btn").onclick = closeAvDlg;
  bindDialogBackdropClose($("avatar-dlg"), closeAvDlg);
  $("av-save-btn").onclick = async () => {
    const chName = state.avEditChannel;
    if (!chName) return;
    try {
      const res = await api("/api/channels/config", {
        method: "POST",
        json: { channel: chName, avatar_url: state.avDraft.url, grad_index: state.avDraft.gradIndex }
      });
      if (res.channel_meta) state.channelMeta = res.channel_meta;
      else state.channelMeta[chName] = { ...(state.channelMeta[chName] || {}), avatar_url: state.avDraft.url, grad_index: state.avDraft.gradIndex };
      saveCache();
      closeAvDlg();
      render();
    } catch (err) {
      showToast("保存失败：" + err.message);
    }
  };

  // ===================== IN-PLACE FLIP LIGHTBOX (MULTI-IMAGE SWIPE & KEYBOARD) =====================
  let lbOriginEl = null;
  let lbItems = [];
  let lbIndex = 0;

  function computeLightboxTargetRect(imgEl) {
    const vw = window.innerWidth, vh = window.innerHeight;
    const maxW = vw * 0.96, maxH = vh * 0.88;
    const nw = imgEl.naturalWidth || 16, nh = imgEl.naturalHeight || 9;
    const scale = Math.min(maxW / nw, maxH / nh);
    const w = nw * scale, h = nh * scale;
    return { left: (vw - w) / 2, top: (vh - h) / 2, width: w, height: h };
  }

  function syncLightboxControls() {
    const multi = lbItems.length > 1;
    const cnt = $("lb-counter");
    const prev = $("lb-prev");
    const next = $("lb-next");
    if (cnt) {
      cnt.textContent = multi ? `${lbIndex + 1} / ${lbItems.length}` : "";
      cnt.classList.toggle("show", multi);
    }
    if (prev) {
      prev.classList.toggle("show", multi);
      prev.disabled = lbIndex <= 0;
    }
    if (next) {
      next.classList.toggle("show", multi);
      next.disabled = lbIndex >= lbItems.length - 1;
    }
  }

  function showLightboxIndex(nextIdx) {
    if (nextIdx < 0 || nextIdx >= lbItems.length) return;
    lbIndex = nextIdx;
    const item = lbItems[lbIndex];
    lbOriginEl = item.el || null;
    const lbImg = $("lb-img");
    syncLightboxControls();
    const fit = () => {
      const target = computeLightboxTargetRect(lbImg);
      lbImg.style.left = `${target.left}px`;
      lbImg.style.top = `${target.top}px`;
      lbImg.style.width = `${target.width}px`;
      lbImg.style.height = `${target.height}px`;
    };
    lbImg.onload = fit;
    lbImg.src = item.src;
    if (lbImg.complete && lbImg.naturalWidth) fit();
  }

  function openLightbox(src, originEl) {
    const overlay = $("lightbox");
    const lbImg = $("lb-img");
    const grid = originEl ? originEl.closest(".media-grid") : null;
    if (grid) {
      const imgs = [...grid.querySelectorAll("img[data-lightbox]")];
      lbItems = imgs.map((el) => ({ src: el.dataset.lightbox, el }));
      lbIndex = Math.max(0, imgs.indexOf(originEl));
    } else {
      lbItems = [{ src, el: originEl || null }];
      lbIndex = 0;
    }
    lbOriginEl = originEl || null;
    lbImg.src = src;
    syncLightboxControls();

    const r = originEl ? originEl.getBoundingClientRect() : { left: window.innerWidth / 2 - 40, top: window.innerHeight / 2 - 40, width: 80, height: 80 };
    lbImg.style.transition = "none";
    lbImg.style.left = `${r.left}px`;
    lbImg.style.top = `${r.top}px`;
    lbImg.style.width = `${r.width}px`;
    lbImg.style.height = `${r.height}px`;
    lbImg.style.borderRadius = "10px";
    lbImg.style.opacity = "1";

    const expand = () => {
      const target = computeLightboxTargetRect(lbImg);
      lbImg.getBoundingClientRect();
      lbImg.style.transition = "";
      overlay.classList.add("open");
      lbImg.style.left = `${target.left}px`;
      lbImg.style.top = `${target.top}px`;
      lbImg.style.width = `${target.width}px`;
      lbImg.style.height = `${target.height}px`;
      lbImg.style.borderRadius = "12px";
    };
    if (lbImg.complete && lbImg.naturalWidth) expand();
    else lbImg.onload = expand;
  }

  function closeLightbox() {
    const overlay = $("lightbox");
    const lbImg = $("lb-img");
    if (!overlay.classList.contains("open")) return;
    overlay.classList.remove("open");
    if (lbOriginEl && lbOriginEl.isConnected) {
      const r = lbOriginEl.getBoundingClientRect();
      lbImg.style.left = `${r.left}px`;
      lbImg.style.top = `${r.top}px`;
      lbImg.style.width = `${r.width}px`;
      lbImg.style.height = `${r.height}px`;
      lbImg.style.borderRadius = "10px";
      setTimeout(() => { if (!overlay.classList.contains("open")) lbImg.style.opacity = "0"; }, 260);
    } else {
      lbImg.style.opacity = "0";
    }
  }
  $("lb-prev").onclick = (e) => { e.stopPropagation(); showLightboxIndex(lbIndex - 1); };
  $("lb-next").onclick = (e) => { e.stopPropagation(); showLightboxIndex(lbIndex + 1); };
  (() => {
    const ov = $("lightbox");
    let tx = 0, swiped = false;
    ov.addEventListener("touchstart", (e) => {
      if (e.touches.length === 1) { tx = e.touches[0].clientX; swiped = false; }
    }, { passive: true });
    ov.addEventListener("touchend", (e) => {
      if (!tx || lbItems.length <= 1) { tx = 0; return; }
      const dx = (e.changedTouches[0]?.clientX || tx) - tx;
      tx = 0;
      if (Math.abs(dx) > 48) {
        swiped = true;
        if (dx < 0 && lbIndex < lbItems.length - 1) showLightboxIndex(lbIndex + 1);
        else if (dx > 0 && lbIndex > 0) showLightboxIndex(lbIndex - 1);
      }
    }, { passive: true });
    ov.onclick = (e) => {
      if (swiped) { swiped = false; return; }
      if (e.target.closest(".lb-nav")) return;
      closeLightbox();
    };
  })();

  // ===================== AUTH & WEB PUSH =====================
  $("auth-persist-seg").onclick = (e) => {
    const b = e.target.closest("[data-persist]");
    if (!b) return;
    state.loginPersist = b.dataset.persist;
    document.querySelectorAll("#auth-persist-seg button").forEach((x) => x.classList.toggle("active", x === b));
  };

  $("auth-form").onsubmit = async (e) => {
    e.preventDefault();
    const username = $("auth-user-input").value.trim();
    const password = $("auth-pass-input").value;
    if (!username || !password) { $("auth-err").textContent = "请输入用户名和密码"; return; }
    const btn = $("auth-submit-btn");
    btn.disabled = true;
    $("auth-err").textContent = "";
    try {
      const res = await api("/api/auth/login", {
        method: "POST",
        skipAuthRedirect: true,
        json: { username, password, persist: state.loginPersist }
      });
      state.authReady = true;
      state.sessionToken = res.session_token || "";
      state.username = res.username || username;
      saveStoredSession(state.sessionToken, res.persist || state.loginPersist);
      hideAuthGate();
      const cfg = await api("/api/config");
      state.vapidPublicKey = cfg.vapid_public_key || "";
      state.subscriptionsCount = cfg.subscriptions_count || 0;
      await fetchMessages(true, { force: true });
      initServiceWorker();
    } catch (err) {
      $("auth-err").textContent = err.message || "登录失败";
    } finally {
      btn.disabled = false;
    }
  };

  function urlBase64ToUint8Array(base64String) {
    const padding = "=".repeat((4 - (base64String.length % 4)) % 4);
    const base64 = (base64String + padding).replace(/-/g, "+").replace(/_/g, "/");
    const rawData = window.atob(base64);
    const output = new Uint8Array(rawData.length);
    for (let i = 0; i < rawData.length; ++i) output[i] = rawData.charCodeAt(i);
    return output;
  }

  const NAV_INTENT_CACHE = "onepush-nav-intent-v1";
  const NAV_INTENT_KEY = "/__onepush_pending_nav__";
  const SW_PREFS_KEY = "/__onepush_sw_prefs__";
  const NAV_INTENT_TTL_MS = 30000;
  const handledNavClickIds = new Set();
  let consumingNavIntent = false;

  async function syncSwPrefs() {
    if (typeof caches === "undefined") return;
    try {
      const cache = await caches.open(NAV_INTENT_CACHE);
      await cache.put(
        SW_PREFS_KEY,
        new Response(JSON.stringify({ notifOpen: state.prefs.notifOpen === "list" ? "list" : "chat" }), {
          headers: { "Content-Type": "application/json", "Cache-Control": "no-store" }
        })
      );
    } catch {}
  }

  async function clearPendingNavIntent() {
    if (typeof caches === "undefined") return;
    try {
      const cache = await caches.open(NAV_INTENT_CACHE);
      await cache.delete(NAV_INTENT_KEY);
    } catch {}
  }

  function returnToListFromNotif({ instant = true } = {}) {
    if ($("lightbox")?.classList.contains("open")) closeLightbox();
    closeChMenu();
    if (state.route === "chat") {
      closeChat({ instant });
      return;
    }
    if (state.route !== "list") {
      state.route = "list";
      state.activeChatId = null;
      state.lastChatSig = "";
      syncNavClasses({ instant });
      commitNavBack(makeNavEntry("list"));
    }
  }

  async function openNotificationTarget({ mode, channel, clickId, instant = false } = {}) {
    const effectiveMode = (mode === "list" || state.prefs.notifOpen === "list") ? "list" : "chat";
    const targetCh = String(channel || "").trim();
    if (effectiveMode === "chat" && !targetCh) return false;
    if (clickId) {
      if (handledNavClickIds.has(clickId)) return false;
      handledNavClickIds.add(clickId);
      if (handledNavClickIds.size > 32) {
        const oldest = handledNavClickIds.values().next().value;
        handledNavClickIds.delete(oldest);
      }
    }
    clearPendingNavIntent();

    if (effectiveMode === "list") {
      returnToListFromNotif({ instant: true });
      await fetchMessages(true, { force: true });
      return true;
    }

    if ($("lightbox")?.classList.contains("open")) closeLightbox();
    closeChMenu();

    const alreadyInTarget = state.route === "chat" && state.activeChatId === targetCh;
    const hasLocalChannel = buildChannels().some((c) => c.id === targetCh);
    const useInstant = instant || state.route !== "list";

    if (alreadyInTarget) {
      await fetchMessages(true, { force: true });
      if (state.route === "chat" && state.activeChatId === targetCh) {
        renderChatRoom(buildChannels(), true);
        markChannelRead(targetCh, { deferListReorder: false, skipChatRender: true });
      }
      return true;
    }

    if (hasLocalChannel) {
      openChat(targetCh, { instant: useInstant, replaceHistory: true });
      await fetchMessages(true, { force: true });
      if (state.route === "chat" && state.activeChatId === targetCh) {
        const cur = buildChannels().find((c) => c.id === targetCh);
        if (cur && cur.unread > 0) markChannelRead(targetCh, { deferListReorder: false, skipChatRender: true });
      }
      return true;
    }

    await fetchMessages(true, { force: true });
    if (buildChannels().some((c) => c.id === targetCh)) {
      openChat(targetCh, { instant: useInstant, replaceHistory: true });
      return true;
    }
    return false;
  }

  async function consumePendingNavIntent({ instant = true } = {}) {
    if (consumingNavIntent || typeof caches === "undefined") return false;
    if (!state.authReady || $("auth-gate")?.classList.contains("open")) return false;
    consumingNavIntent = true;
    try {
      const cache = await caches.open(NAV_INTENT_CACHE);
      const res = await cache.match(NAV_INTENT_KEY);
      if (!res) return false;
      await cache.delete(NAV_INTENT_KEY);
      const intent = await res.json().catch(() => null);
      if (!intent || (!intent.channel && intent.mode !== "list")) return false;
      const age = Date.now() - Number(intent.ts || 0);
      if (!Number.isFinite(age) || age < -5000 || age > NAV_INTENT_TTL_MS) return false;
      return await openNotificationTarget({
        mode: intent.mode || "",
        channel: intent.channel || "",
        clickId: intent.clickId || "",
        instant
      });
    } catch {
      return false;
    } finally {
      consumingNavIntent = false;
    }
  }

  let swMsgBound = false;
  function bindSwMessages() {
    if (swMsgBound || !("serviceWorker" in navigator)) return;
    swMsgBound = true;
    navigator.serviceWorker.addEventListener("message", async (event) => {
      const msg = event.data || {};
      if (msg.type === "push_received") {
        await fetchMessages(true, { force: true });
      } else if (msg.type === "focus_message") {
        if (!state.authReady || $("auth-gate")?.classList.contains("open")) return;
        const targetMode = msg.mode || "";
        const targetCh = msg.channel || "";
        if (targetMode === "list" || targetCh) {
          await openNotificationTarget({
            mode: targetMode,
            channel: targetCh,
            clickId: msg.clickId || "",
            instant: document.hidden
          });
        } else {
          await fetchMessages(true, { force: true });
        }
      }
    });
  }
  bindSwMessages();

  async function initServiceWorker() {
    if (android || !("serviceWorker" in navigator)) return;
    try {
      const reg = await navigator.serviceWorker.register("/sw.js", { scope: "/" });
      reg.update().catch(() => {});
      state.swReg = reg;
      if (reg.pushManager) {
        const sub = await reg.pushManager.getSubscription();
        state.currentSubscription = sub || null;
        if (sub && state.sessionToken) {
          const j = sub.toJSON();
          api("/api/subscribe", { method: "POST", json: { endpoint: j.endpoint, keys: j.keys } }).catch(() => {});
        }
      }
      bindSwMessages();
      syncSettingsUI();
    } catch {}
  }

  $("push-toggle-btn").onclick = async () => {
    if (android) return android.togglePush();
    const btn = $("push-toggle-btn");
    if (!("PushManager" in window) || !("Notification" in window)) {
      showToast("请在 Safari「添加到主屏幕」后开启推送");
      return;
    }
    btn.disabled = true;
    try {
      if (!state.swReg) await initServiceWorker();
      if (!state.swReg) throw new Error("Service Worker 未就绪");

      if (state.currentSubscription) {
        const ep = state.currentSubscription.endpoint;
        await state.currentSubscription.unsubscribe();
        await api("/api/subscribe", { method: "DELETE", json: { endpoint: ep } }).catch(() => {});
        state.currentSubscription = null;
      } else {
        const perm = await Notification.requestPermission();
        if (perm !== "granted") throw new Error("未授予通知权限");
        if (!state.vapidPublicKey) {
          const cfg = await api("/api/config");
          state.vapidPublicKey = cfg.vapid_public_key || "";
        }
        const sub = await state.swReg.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: urlBase64ToUint8Array(state.vapidPublicKey)
        });
        const j = sub.toJSON();
        await api("/api/subscribe", { method: "POST", json: { endpoint: j.endpoint, keys: j.keys } });
        state.currentSubscription = sub;
      }
      syncSettingsUI();
    } catch (err) {
      showToast(err.message || "推送设置失败");
    } finally {
      btn.disabled = false;
    }
  };

  document.addEventListener("keydown", (e) => {
    if ($("lightbox")?.classList.contains("open")) {
      if (e.key === "ArrowLeft") { e.preventDefault(); showLightboxIndex(lbIndex - 1); return; }
      if (e.key === "ArrowRight") { e.preventDefault(); showLightboxIndex(lbIndex + 1); return; }
    }
    if (e.key === "Escape" && handleBack()) e.preventDefault();
  });

  function handleBack() {
    if ($("lightbox").classList.contains("open")) {
      closeLightbox();
      return true;
    }
    if (["ch-menu-pop", ...DIALOG_IDS].some((id) => $(id).classList.contains("open"))) {
      closeChMenu();
      closeAvDlg();
      closeMsgCtx();
      closeConfirmDlg();
      closeRenameDialog();
      closeFolderCtx();
      return true;
    }
    const ae = document.activeElement;
    if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA")) {
      ae.blur();
      return true;
    }
    if ($("auth-gate").classList.contains("open")) return false;
    if (state.route === "tokens" || state.route === "creds") backToSettings();
    else if (state.route === "folders") backFromFolders();
    else if (state.route === "settings") closeSettings();
    else if (state.route === "chat") closeChat();
    else return false;
    return true;
  }

  if (android) {
    const list = $("tg-list-scroll");
    let pullStart;
    list.addEventListener("touchstart", (e) => {
      pullStart = list.scrollTop === 0 && e.touches.length === 1 ? e.touches[0] : null;
    }, { passive: true });
    list.addEventListener("touchend", (e) => {
      if (!pullStart) return;
      const end = e.changedTouches[0];
      const dy = end.clientY - pullStart.clientY;
      if (dy > 90 && dy > Math.abs(end.clientX - pullStart.clientX)) location.reload();
    });
    document.querySelectorAll(".switch-server").forEach((btn) => {
      btn.onclick = () => android.openServerConfig();
    });
    window.__oneNativePushStateChanged = syncSettingsUI;
    window.__oneNativeBack = handleBack;
    window.__oneNativeOpenTarget = (channel, clickId) => {
      if (!channel) return fetchMessages(true, { force: true });
      return openNotificationTarget({ mode: "", channel, clickId, instant: true });
    };
  }

  function render(opts = {}) {
    applyThemeAndPalette();
    state.pendingListSync = false;
    const allChannels = buildChannels();
    syncAppBadge(allChannels);
    renderFolderBar(allChannels);
    renderListRows(allChannels);
    if (state.activeChatId) renderChatRoom(allChannels, false);
    syncNavClasses({ instant: !!opts.instant, preserveDrag: true });
  }

  if (darkMQ && darkMQ.addEventListener) {
    darkMQ.addEventListener("change", () => { if (state.prefs.theme === "system") applyThemeAndPalette(); });
  }

  function syncOnResume() {
    if (!state.authReady) return;
    if (document.hidden) return;
    if ($("auth-gate")?.classList.contains("open")) return;
    consumePendingNavIntent({ instant: true });
    if (state.route === "chat" && state.activeChatId) {
      markChannelRead(state.activeChatId, { deferListReorder: false });
    }
    const now = Date.now();
    if (now - lastResumeSync < 800) return;
    lastResumeSync = now;
    fetchMessages(true);
  }
  document.addEventListener("visibilitychange", syncOnResume);
  window.addEventListener("focus", syncOnResume);
  window.addEventListener("pageshow", syncOnResume);
  setInterval(() => {
    if (state.authReady && !document.hidden && !$("auth-gate")?.classList.contains("open")) fetchMessages(true);
  }, 20000);
  setInterval(tickApprovalCountdowns, 1000);
  setInterval(() => {
    if (state.authReady && !document.hidden && !$("auth-gate")?.classList.contains("open") && hasPendingApproval()) {
      fetchMessages(true);
    }
  }, 4000);

  // Boot
  initNavHistory();
  syncSwPrefs();
  render({ instant: true });
  api("/api/config", { skipAuthRedirect: true }).then(async (cfg) => {
    state.authReady = true;
    state.vapidPublicKey = cfg.vapid_public_key || "";
    state.subscriptionsCount = cfg.subscriptions_count || 0;
    if (cfg.username) state.username = cfg.username;
    hideAuthGate();
    initServiceWorker();
    await fetchMessages(true);
    if (state.route === "chat" && state.activeChatId) {
      clearPendingNavIntent();
      openChat(state.activeChatId, { fromPopstate: true, instant: true });
    } else if (state.route === "settings") {
      openSettings({ fromPopstate: true, instant: true });
    } else if (state.route === "tokens") {
      openTokensSubpage({ fromPopstate: true, instant: true });
    } else if (state.route === "creds") {
      openCredsSubpage({ fromPopstate: true, instant: true });
    } else if (state.route === "folders") {
      openFoldersSubpage("settings", "", { fromPopstate: true, instant: true });
    } else {
      await consumePendingNavIntent({ instant: true });
    }
  }).catch(() => {
    state.authReady = false;
    showAuthGate("");
  });
})();
