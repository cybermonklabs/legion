self.importScripts("./push-label.js");

let pushHandled = Promise.resolve();

/** The newest snapshot this worker has shown for each tag. A read of the shown notifications is
 *  not enough on its own: the browser can list a notification after the `showNotification` that
 *  made it has resolved, and an older push for the same ask would then replace the newer one, so
 *  the next push would close that ask as stale and the person would lose a wait that stands. */
const shownByTag = new Map();

self.addEventListener("push", (event) => {
  const notification = event.data ? event.data.json()?.notification : event.notification;
  if (!notification) return;
  const handling = pushHandled.then(() => showPush(notification));
  pushHandled = handling.catch(() => {});
  event.waitUntil(handling);
});

async function showPush(notification) {
  const { title, body, tag, lang, silent, data } = notification;
  const snapshotTime = Date.parse(data?.as_of);
  const shownNotifications = await self.registration.getNotifications();
  let existing;
  let existingTime = -Infinity;
  for (const shown of shownNotifications) {
    if (shown.tag !== tag) continue;
    const time = Date.parse(shown.data?.as_of);
    if (!existing || time >= existingTime) {
      existing = shown;
      existingTime = Number.isFinite(time) ? time : -Infinity;
    }
  }
  const remembered = shownByTag.get(tag);
  if (remembered !== undefined && remembered.time > existingTime) {
    existing = remembered;
    existingTime = remembered.time;
  }
  const keepExisting =
    Number.isFinite(existingTime) &&
    (!Number.isFinite(snapshotTime) || existingTime > snapshotTime);
  const shownData = { ...data, navigate: data?.navigate ?? notification.navigate };
  if (keepExisting) {
    await self.registration.showNotification(existing.title, {
      body: existing.body,
      tag,
      data: existing.data,
      lang: existing.lang,
      silent: true,
    });
  } else {
    await self.registration.showNotification(title, {
      body,
      tag,
      data: shownData,
      lang,
      silent,
      renotify:
        existing !== undefined &&
        typeof data?.found_at === "string" &&
        existing.data?.found_at !== data.found_at,
    });
  }
  const nowShown = keepExisting
    ? {
        body: existing.body,
        data: existing.data,
        lang: existing.lang,
        time: existingTime,
        title: existing.title,
      }
    : { body, data: shownData, lang, time: snapshotTime, title };
  if (Number.isFinite(nowShown.time)) shownByTag.set(tag, nowShown);
  if (existing) {
    const copies = await self.registration.getNotifications({ tag });
    for (const old of copies.slice(0, -1)) old.close();
  }
  if (!data?.complete || !Number.isFinite(snapshotTime)) return;
  const waiting = new Set(data.waiting.map((id) => `ask-${id}`));
  for (const shown of shownNotifications) {
    if (shown.tag === tag || waiting.has(shown.tag)) continue;
    const listed = Date.parse(shown.data?.as_of);
    const known = shownByTag.get(shown.tag)?.time;
    const at = Number.isFinite(known)
      ? Math.max(Number.isFinite(listed) ? listed : -Infinity, known)
      : listed;
    if (at < snapshotTime) {
      shown.close();
      shownByTag.delete(shown.tag);
    }
  }
}

self.addEventListener("notificationclose", (event) => {
  shownByTag.delete(event.notification.tag);
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  shownByTag.delete(event.notification.tag);
  const navigate = event.notification.data?.navigate;
  if (typeof navigate !== "string" || navigate === "") return;
  event.waitUntil(openAsk(navigate));
});

async function openAsk(navigate) {
  const address = new URL(navigate, self.location.origin);
  if (address.protocol !== "https:" && address.protocol !== "http:") return;
  await self.clients.claim();
  const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  const current = windows.find((client) => new URL(client.url).origin === self.location.origin);
  if (current) {
    await current.focus();
    await current.navigate(address.href);
  } else {
    await self.clients.openWindow(address.href);
  }
}

self.addEventListener("pushsubscriptionchange", (event) => {
  const subscription = event.newSubscription;
  if (!subscription || !self.navigator.locks) return;
  event.waitUntil(
    self.navigator.locks.request("dispatch-push", () => saveSubscription(subscription))
  );
});

async function saveSubscription(subscription) {
  const signal = AbortSignal.timeout(15_000);
  const identity = await fetch("/auth/whoami", {
    credentials: "same-origin",
    cache: "no-store",
    redirect: "manual",
    signal,
  });
  if (!identity.ok) return;
  const { kind, login, former } = await identity.json();
  const enrollment = await self.dispatchPushLabel.read();
  if (kind !== "user" || former || !enrollment || enrollment.login !== login) return;
  const { endpoint, keys } = subscription.toJSON();
  const response = await fetch("/api/v2/me/push-subscriptions", {
    method: "POST",
    credentials: "same-origin",
    redirect: "error",
    signal,
    headers: { "Content-Type": "application/json", "Dispatch-Login": enrollment.login },
    body: JSON.stringify({ endpoint, keys, device_label: enrollment.label }),
  });
  if (!response.ok)
    throw new Error(`Dispatch refused the replacement subscription (${response.status})`);
}
