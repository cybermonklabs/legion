self.importScripts("./push-label.js");

self.addEventListener("push", (event) => {
  if (!event.data) return;
  const { notification, dispatch } = event.data.json();
  if (!notification) return;
  event.waitUntil(showPush(notification, dispatch));
});

async function showPush(notification, dispatch) {
  const { title, body, tag, navigate, lang, silent } = notification;
  await self.registration.showNotification(title, { body, tag, data: { navigate }, lang, silent });
  if (!dispatch?.complete) return;
  const waiting = new Set(dispatch.waiting.map((id) => `ask-${id}`));
  for (const shown of await self.registration.getNotifications()) {
    if (!waiting.has(shown.tag)) shown.close();
  }
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const navigate = event.notification.data?.navigate;
  if (typeof navigate !== "string" || navigate === "") return;
  event.waitUntil(openAsk(navigate));
});

async function openAsk(navigate) {
  const address = new URL(navigate, self.location.origin);
  if (address.protocol !== "https:" && address.protocol !== "http:") return;
  // The tab that registered the worker cannot be navigated until the worker controls it.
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
  if (event.newSubscription) event.waitUntil(saveSubscription(event.newSubscription));
});

async function saveSubscription(subscription) {
  const identity = await fetch("/auth/whoami", {
    credentials: "same-origin",
    cache: "no-store",
    redirect: "manual",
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
    headers: { "Content-Type": "application/json", "Dispatch-Login": enrollment.login },
    body: JSON.stringify({ endpoint, keys, device_label: enrollment.label }),
  });
  if (!response.ok)
    throw new Error(`Dispatch refused the replacement subscription (${response.status})`);
}
