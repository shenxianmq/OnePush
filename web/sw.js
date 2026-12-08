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

      const params = new URLSearchParams();
      if (payload.id) params.set("msg", payload.id);
      if (payload.group) params.set("channel", payload.group);
      const qs = params.toString();
      const appTarget = qs ? `/?${qs}` : targetUrl;

      const clientsList = await self.clients.matchAll({
        type: "window",
        includeUncontrolled: true
      });

      for (const client of clientsList) {
        if ("focus" in client) {
          await client.focus();
          client.postMessage({
            type: "focus_message",
            id: payload.id || "",
            channel: payload.group || ""
          });
          return;
        }
      }
      await self.clients.openWindow(appTarget);
    })()
  );
});
