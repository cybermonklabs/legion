self.importScripts("./push-label.js");

let pushHandled = Promise.resolve();

self.addEventListener("push", (event) => {
  const notification = event.data ? event.data.json()?.notification : event.notification;
  if (!notification) return;
  const proposed = !event.data;
  const handling = pushHandled.then(() => handlePush(notification, proposed));
  pushHandled = handling.catch(() => {});
  event.waitUntil(handling);
});

async function handlePush(notification, proposed) {
  let displayed = false;
  const show = () =>
    showPush(notification, () => {
      displayed = true;
    });
  try {
    if (self.navigator.locks) await self.navigator.locks.request("dispatch-push", show);
    else await show();
  } catch (error) {
    if (!proposed) throw error;
  }
  if (proposed && !displayed) await showNeutralPush();
}

function pushReadKeys(tag, navigate, artifactId, approvalArtifactIds) {
  if (typeof tag !== "string" || !tag.startsWith("ask-")) return [];
  const keys = [["ask", tag.slice(4)]];
  if (typeof artifactId === "string") keys.push(["artifact", artifactId]);
  if (Array.isArray(approvalArtifactIds)) {
    for (const id of approvalArtifactIds) {
      if (typeof id === "string") keys.push(["artifact", id]);
    }
  }
  if (typeof navigate !== "string") return keys;
  try {
    const { pathname } = new URL(navigate, self.location.origin);
    const issue = /^\/issues\/([^/]+)\/asks\/[^/]+$/u.exec(pathname);
    if (issue) keys.push(["issue", decodeURIComponent(issue[1])]);
    const document = /^\/projects\/([^/]+)\/documents\/([^/]+)$/u.exec(pathname);
    if (document) {
      keys.push(["doc-summary", decodeURIComponent(document[1]), decodeURIComponent(document[2])]);
    }
  } catch {}
  return keys;
}

function refusesPush(tag, navigate, artifactId, approvalArtifactIds) {
  return self.dispatchPushLabel.refusesRead
    ? self.dispatchPushLabel
        .refusesRead(pushReadKeys(tag, navigate, artifactId, approvalArtifactIds))
        .catch(() => undefined)
    : undefined;
}

function showNeutralPush() {
  return self.registration.showNotification("Dispatch", {
    tag: "dispatch-push-refused",
    navigate: self.location.origin,
    silent: true,
  });
}

async function showPush(notification, markDisplayed) {
  const { data, tag: proposedTag } = notification;
  const enrollment = await self.dispatchPushLabel.read().catch(() => null);
  const recipient = data?.recipient_login;
  if (!recipient || recipient !== enrollment?.login) return;

  const tag =
    proposedTag === "dispatch-push" && typeof data.ask_id === "string"
      ? `ask-${data.ask_id}`
      : proposedTag;
  const snapshotTime = Date.parse(data.as_of);
  const shown = (await self.registration.getNotifications()).filter(
    (row) => row.data?.recipient_login === recipient
  );
  await presentPush(notification, tag, snapshotTime, shown, markDisplayed);
  if (!data.complete || !Number.isFinite(snapshotTime)) return;
  const waiting = new Set(data.waiting.map((id) => `ask-${id}`));
  for (const row of shown) {
    if (row.tag !== tag && !waiting.has(row.tag) && Date.parse(row.data?.as_of) < snapshotTime) {
      row.close();
    }
  }
}

async function presentPush(notification, tag, snapshotTime, shownNotifications, markDisplayed) {
  const { lang, silent, data } = notification;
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
  const keepExisting =
    Number.isFinite(existingTime) &&
    (!Number.isFinite(snapshotTime) || existingTime > snapshotTime);
  const navigate = data?.navigate ?? notification.navigate;
  const displayNavigate = keepExisting ? (existing.data?.navigate ?? navigate) : navigate;
  const displayData = { ...(keepExisting ? existing.data : data) };
  const otherData = keepExisting ? data : existing?.data;
  if (typeof otherData?.artifact_id === "string") displayData.artifact_id ??= otherData.artifact_id;
  if (Array.isArray(otherData?.approval_artifact_ids)) {
    displayData.approval_artifact_ids ??= otherData.approval_artifact_ids;
  }
  const { artifact_id: artifactId, approval_artifact_ids: approvalArtifactIds } = displayData;
  const refused = await refusesPush(tag, displayNavigate, artifactId, approvalArtifactIds);
  if (refused !== false) {
    for (const shown of shownNotifications) {
      const shownNavigate = shown.data?.navigate ?? navigate;
      if (
        refused &&
        shown.tag === tag &&
        (await refusesPush(
          tag,
          shownNavigate,
          shown.data?.artifact_id ?? artifactId,
          shown.data?.approval_artifact_ids ?? approvalArtifactIds
        ))
      ) {
        shown.close();
      }
    }
    return;
  }
  if (keepExisting) {
    await self.registration.showNotification(existing.title, {
      body: existing.body,
      tag,
      data: displayData,
      lang: existing.lang,
      silent: true,
    });
  } else {
    await self.registration.showNotification(data?.title ?? notification.title, {
      body: data?.body ?? notification.body,
      tag,
      data: { ...displayData, navigate },
      lang,
      silent,
      renotify:
        existing !== undefined &&
        typeof data?.found_at === "string" &&
        existing.data?.found_at !== data.found_at,
    });
  }
  markDisplayed();
  if (existing) {
    const copies = await self.registration.getNotifications({ tag });
    for (const old of copies.slice(0, -1)) old.close();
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
