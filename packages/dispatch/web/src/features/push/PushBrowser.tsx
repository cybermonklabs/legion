import { hashKey, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import { api } from "../../api/client";
import { knownReadRefusal, useRefusedReads } from "../../api/page-error";
import { myInboxCountQuery, whoAmIQuery } from "../../api/queries";
import { subscribeReadAccess } from "../../api/query-client";
import { waitingOnYou } from "../inbox/BlockedOnYou";
import { nodeRouteFromHref } from "../refs/routes";
import { referenceReadKeys } from "../refs/target-id";
import {
  enrollmentStorage,
  pushDeviceQuery,
  reconcileAppBadge,
  updateAppBadge,
  withPushLock,
} from "./browser-push";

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

function pushDisplayKey(key: QueryKey): key is readonly string[] {
  const [kind, id, slug] = key;
  if (typeof id !== "string") return false;
  return kind === "doc-summary"
    ? key.length === 3 && typeof slug === "string"
    : key.length === 2 && (kind === "ask" || kind === "issue" || kind === "artifact");
}

export function PushBrowser({ login }: { login: string }): null {
  const client = useQueryClient();
  const { data: device } = useQuery(pushDeviceQuery(login));
  const registration = device?.registration;
  const countRead = myInboxCountQuery();
  const { data: counts, dataUpdatedAt } = useQuery({ ...countRead, enabled: false });
  const countRefused = useRefusedReads()([countRead.queryKey]);
  const badge = countRefused ? null : counts?.asks_waiting;

  useEffect(() => {
    if (!navigator.setAppBadge || !navigator.clearAppBadge) return;
    const identity = whoAmIQuery();
    const identityHash = hashKey(identity.queryKey);
    void reconcileAppBadge(client, login).catch(() => undefined);
    return client.getQueryCache().subscribe((event) => {
      if (
        event.query.queryHash !== identityHash ||
        event.type !== "updated" ||
        event.action.type !== "success" ||
        event.action.manual === true
      ) {
        return;
      }
      const reader = client.getQueryData(identity.queryKey);
      if (reader && !reader.former) {
        void reconcileAppBadge(client, reader.login, login).catch(() => undefined);
      }
    });
  }, [client, login]);

  useEffect(() => {
    if (badge === undefined) return;
    const abort = new AbortController();
    void updateAppBadge(client, login, badge, abort.signal).catch(() => undefined);
    return () => abort.abort();
  }, [badge, client, login]);

  useEffect(() => {
    if (!registration || dataUpdatedAt === 0) return;
    const abort = new AbortController();
    void closeFinished(registration, login, abort.signal).catch(() => undefined);
    return () => abort.abort();
  }, [registration, dataUpdatedAt, login]);
  useEffect(() => {
    const registration = device?.registration;
    const abort = new AbortController();
    const stop = subscribeReadAccess(client, ({ keys, refused, at }) => {
      const displayKeys = keys.filter(pushDisplayKey);
      if (displayKeys.length === 0 && !refused) return;
      const apply = async () => {
        if (displayKeys.length > 0) {
          await enrollmentStorage()
            .then((storage) => storage.recordReadAccess(login, { keys: displayKeys, refused, at }))
            .catch(() => undefined);
        }
        if (!registration || !refused || abort.signal.aborted) return;
        const notifications = await registration.getNotifications();
        if (abort.signal.aborted) return;
        const documentRefused = displayKeys.some(
          ([kind]) => kind === "artifact" || kind === "doc-summary"
        );
        for (const notification of notifications) {
          const { tag, data } = notification;
          if (!tag.startsWith("ask-")) continue;
          if (typeof data?.recipient_login === "string" && data.recipient_login !== login) continue;
          if (
            documentRefused &&
            typeof data?.recipient_login !== "string" &&
            typeof data?.artifact_id !== "string" &&
            !Array.isArray(data?.approval_artifact_ids)
          ) {
            notification.close();
            continue;
          }
          const route =
            typeof data?.navigate === "string" ? nodeRouteFromHref(data.navigate) : undefined;
          const reads = [["ask", tag.slice(4)], ...referenceReadKeys(route)];
          if (typeof data?.artifact_id === "string") reads.push(["artifact", data.artifact_id]);
          if (Array.isArray(data?.approval_artifact_ids)) {
            for (const id of data.approval_artifact_ids) {
              if (typeof id === "string") reads.push(["artifact", id]);
            }
          }
          if (reads.some((read) => knownReadRefusal(client, read))) notification.close();
        }
      };
      void withPushLock(apply).catch(() => undefined);
    });
    return () => {
      stop();
      abort.abort();
    };
  }, [client, device, login]);
  return null;
}
