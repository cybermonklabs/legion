import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";

import { api } from "../../api/client";
import { asksWaitingCountQuery } from "../../api/queries";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { pushDeviceQuery } from "./browser-push";

export function CloseFormerPush(): null {
  useEffect(() => {
    if (!navigator.serviceWorker) return;
    const abort = new AbortController();
    void navigator.serviceWorker
      .getRegistration("/")
      .then((registration) => registration?.getNotifications())
      .then((notifications) => {
        if (!abort.signal.aborted) {
          for (const notification of notifications ?? []) notification.close();
        }
      })
      .catch(() => undefined);
    return () => abort.abort();
  }, []);
  return null;
}

async function closeFinished(
  registration: ServiceWorkerRegistration,
  login: string,
  signal: AbortSignal
): Promise<void> {
  const notifications = await registration.getNotifications();
  if (signal.aborted || !notifications.some(({ tag }) => tag.startsWith("ask-"))) return;
  const inbox = await api.getInbox();
  if (signal.aborted) return;
  const waiting = new Set(waitingOnYou(inbox, login).map(({ id }) => `ask-${id}`));
  const candidates = new Map<string, unknown>();
  for (const { tag, data } of notifications) {
    if (tag.startsWith("ask-") && !waiting.has(tag)) candidates.set(tag, data?.as_of);
  }
  if (candidates.size === 0) return;
  const current = await registration.getNotifications();
  if (signal.aborted) return;
  for (const notification of current) {
    const { tag, data } = notification;
    if (candidates.has(tag) && candidates.get(tag) === data?.as_of) notification.close();
  }
}

export function PushBrowser({ login }: { login: string }): null {
  const { data: device } = useQuery(pushDeviceQuery(login));
  const registration = device?.registration;
  const { data: count, dataUpdatedAt } = useQuery({ ...asksWaitingCountQuery(), enabled: false });

  useEffect(() => {
    if (count !== undefined) void navigator.setAppBadge?.(count).catch(() => undefined);
  }, [count]);

  // Refresh the Inbox while an ask notification is shown even if the count stayed the same:
  // one ask may have ended and another may have started.
  useEffect(() => {
    if (!registration || dataUpdatedAt === 0) return;
    const abort = new AbortController();
    void closeFinished(registration, login, abort.signal).catch(() => undefined);
    return () => abort.abort();
  }, [registration, dataUpdatedAt, login]);
  return null;
}
