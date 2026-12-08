self.addEventListener("install", () => {
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

self.addEventListener("push", (event) => {
  let data = {
    id: "",
    title: "One 通知",
    body: "收到一条新消息",
    group: "",
    url: "",
    image: "",
    icon: ""
  };

  if (event.data) {
    try {
      const parsed = event.data.json();
      if (parsed && typeof parsed === "object") {
        data = { ...data, ...parsed };
      }
    } catch {
      const text = event.data.text();
      if (text) data.body = text;
    }
  }

  const rawTitle = (data.title || "One 通知").trim();
  const rawGroup = (data.group || "").trim();
  const title = rawGroup && !rawTitle.toLowerCase().startsWith(rawGroup.toLowerCase())
    ? `${rawGroup} · ${rawTitle}`
    : rawTitle;
  const iconUrl = data.icon && (data.icon.startsWith("/") || data.icon.startsWith("https://") || data.icon.startsWith("http://"))
    ? data.icon
    : "/icon-fatpup-192-v3.png";
  const options = {
    body: data.body || "",
    icon: iconUrl,
    image: data.image || undefined,
    badge: "/icon-fatpup-192-v3.png",
    tag: data.id || undefined,
    data: {
      id: data.id || "",
      group: data.channel_id || rawGroup,
      url: data.url || "/"
    }
  };

  event.waitUntil(
    (async () => {
      // iOS requires every push event to show a visible notification.
      await self.registration.showNotification(title, options);
      if (self.navigator && typeof self.navigator.setAppBadge === "function") {
        try {
          const badgeNum = Number(data.unread_count);
          await self.navigator.setAppBadge(badgeNum > 0 ? badgeNum : 1);
        } catch {
          // Ignore badge errors on unsupported environments.
        }
      }
      const clientsList = await self.clients.matchAll({
        type: "window",
        includeUncontrolled: true
      });
      for (const client of clientsList) {
        client.postMessage({ type: "push_received", message: data });
      }
    })()
  );
});

const NAV_INTENT_CACHE = "onepush-nav-intent-v1";
const NAV_INTENT_KEY = "/__onepush_pending_nav__";
const SW_PREFS_KEY = "/__onepush_sw_prefs__";

async function readNotifOpenMode() {
  if (typeof caches === "undefined") return "chat";
  try {
    const cache = await caches.open(NAV_INTENT_CACHE);
    const res = await cache.match(SW_PREFS_KEY);
    if (!res) return "chat";
    const prefs = await res.json().catch(() => null);
    return prefs && prefs.notifOpen === "list" ? "list" : "chat";
  } catch {
    return "chat";
  }
}

async function writePendingNavIntent(intent) {
  if (!intent || (!intent.channel && intent.mode !== "list") || typeof caches === "undefined") return;
  try {
    const cache = await caches.open(NAV_INTENT_CACHE);
    await cache.put(
      NAV_INTENT_KEY,
      new Response(JSON.stringify(intent), {
        headers: { "Content-Type": "application/json", "Cache-Control": "no-store" }
      })
    );
  } catch {
    // Ignore Cache Storage errors in restricted contexts.
  }
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const payload = (event.notification && event.notification.data) || {};
  const targetUrl = payload.url && payload.url !== "/" ? payload.url : "/";
  const isExternal = /^https?:\/\//i.test(targetUrl) && !targetUrl.startsWith(self.location.origin);

  event.waitUntil(
    (async () => {
      if (isExternal) {
        await self.clients.openWindow(targetUrl);
        return;
      }

      const openMode = await readNotifOpenMode();
      const channel = openMode === "chat" ? (payload.group || "").trim() : "";
      const msgId = (payload.id || "").trim();
      const clickId = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;

      let appTarget = targetUrl;
      if (openMode === "chat") {
        const params = new URLSearchParams();
        if (msgId) params.set("msg", msgId);
        if (channel) params.set("channel", channel);
        const qs = params.toString();
        appTarget = qs ? `/?${qs}` : targetUrl;
      } else {
        appTarget = "/";
      }

      // Persist click intent before focusing/opening so iOS PWA wakeups recover
      // even when postMessage is dropped during WebView thaw or openWindow strips query params.
      if (openMode === "list" || channel) {
        await writePendingNavIntent({ clickId, mode: openMode, channel, id: msgId, ts: Date.now() });
      }

      const clientsList = await self.clients.matchAll({
        type: "window",
        includeUncontrolled: true
      });

      const orderedClients = [...clientsList].sort((a, b) => {
        const aScore = (a.focused ? 2 : 0) + (a.visibilityState === "visible" ? 1 : 0);
        const bScore = (b.focused ? 2 : 0) + (b.visibilityState === "visible" ? 1 : 0);
        return bScore - aScore;
      });

      for (const client of orderedClients) {
        if ("focus" in client) {
          try {
            await client.focus();
            client.postMessage({
              type: "focus_message",
              clickId,
              mode: openMode,
              id: msgId,
              channel
            });
            return;
          } catch {
            // Try next client or fall back to openWindow.
          }
        }
      }
      await self.clients.openWindow(appTarget);
    })()
  );
});
