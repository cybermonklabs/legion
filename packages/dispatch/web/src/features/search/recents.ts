import { type QueryClient, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useSyncExternalStore } from "react";

import { knownReadRefusal, useRefusedReads } from "../../api/page-error";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { refusedArtifactIdsWithoutAddress, subscribeReadAccess } from "../../api/query-client";
import type { Artifact, IssueDetails } from "../../api/types";
import { usePageAddress } from "../../lib/page-address";
import { useThreadsHere } from "../conversation-tree/tree-here";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { useIssuePageChoice } from "../issue-page/choice";
import {
  buildIssuePath,
  buildProjectPath,
  documentRouteOf,
  parseIssuePath,
} from "../refs/page-routes";
import { documentSummaryQuery } from "../refs/reference-target";
import { nodeRouteFromHref } from "../refs/routes";
import { referenceReadKeys } from "../refs/target-id";
import { userPreferenceStorageKey } from "../shell/userPreference";

export const RECENT_LIMIT = 8;

export interface RecentItem {
  documentId?: string;
  label: string;
  path: string;
}

function storageKey(login: string): string {
  return userPreferenceStorageKey(login, "search.recents");
}

const recentRowsChanged = "dispatch:recent-rows-changed";

function accessPrefix(login: string): string {
  return `${userPreferenceStorageKey(login, "search.recent-access")}:`;
}

function recentIdentity(key: QueryKey): string | undefined {
  const [kind, id, slug] = key;
  if (typeof id !== "string") return undefined;
  if (
    ((kind === "issue" || kind === "issue-summary") && key.length === 2) ||
    (kind === "issue" && slug === "full" && key.length === 3)
  ) {
    return JSON.stringify(["issue", id]);
  }
  if (kind === "doc-summary" && typeof slug === "string" && key.length === 3) {
    return JSON.stringify(["artifact-ref", `${id}/${slug}`]);
  }
  if ((kind === "artifact" || kind === "artifact-ref") && key.length === 2) {
    return JSON.stringify([kind, id]);
  }
  return undefined;
}

type RecentAccess = readonly [refusedAt: number, readAt: number];

function readRecentAccess(key: string): RecentAccess {
  const [refused, read] = (window.localStorage.getItem(key) ?? "").split(":", 2);
  const refusedAt = Number(refused);
  const readAt = Number(read);
  return [Number.isFinite(refusedAt) ? refusedAt : 0, Number.isFinite(readAt) ? readAt : 0];
}

function recentAccessFor(login: string, key: QueryKey): RecentAccess {
  const identity = recentIdentity(key);
  return identity === undefined ? [0, 0] : readRecentAccess(`${accessPrefix(login)}${identity}`);
}

function sharedRefusal(login: string, key: QueryKey): boolean {
  const [refusedAt, readAt] = recentAccessFor(login, key);
  return refusedAt > 0 && refusedAt >= readAt;
}

function storedItems(value: string | null): RecentItem[] {
  if (value === null) {
    return [];
  }
  try {
    const parsed: unknown = JSON.parse(value);
    if (!Array.isArray(parsed)) {
      return [];
    }
    return parsed.filter(
      (item): item is RecentItem =>
        typeof item === "object" &&
        item !== null &&
        typeof (item as RecentItem).label === "string" &&
        typeof (item as RecentItem).path === "string"
    );
  } catch {
    return [];
  }
}

export function readRecents(login: string | undefined): RecentItem[] {
  return login === undefined
    ? []
    : storedItems(window.localStorage.getItem(storageKey(login))).slice(0, RECENT_LIMIT);
}

function recordRecent(client: QueryClient, login: string, item: RecentItem): void {
  const kept = readRecents(login).filter(
    (older) =>
      older.path !== item.path &&
      !recentReadKeys(client, older).some((key) => sharedRefusal(login, key))
  );
  saveRecents(login, [item, ...kept].slice(0, RECENT_LIMIT));
}

function saveRecents(login: string, items: readonly RecentItem[]): void {
  const key = storageKey(login);
  const value = JSON.stringify(items);
  try {
    if (window.localStorage.getItem(key) === value) return;
    window.localStorage.setItem(key, value);
    window.dispatchEvent(new Event(recentRowsChanged));
  } catch {}
}

export function recentReadKeys(client: QueryClient, item: RecentItem) {
  const route = nodeRouteFromHref(item.path);
  const keys = referenceReadKeys(route);
  if (route?.kind === "document") {
    const query = projectArtifactQuery(route);
    keys.push(query.queryKey);
    const documentId =
      typeof item.documentId === "string"
        ? item.documentId
        : (client.getQueryData(query.queryKey)?.id ??
          client.getQueryData(documentSummaryQuery(route.project, route.slug).queryKey)?.id);
    if (documentId !== undefined) keys.push(["artifact", documentId]);
  }
  return keys;
}

const refusedRecentAddresses = new WeakMap<
  QueryClient,
  { readonly login: string; readonly addresses: ReadonlyMap<string, string> }
>();

function checkRecents(
  client: QueryClient,
  login: string,
  refused: (keys: readonly QueryKey[]) => boolean,
  items = readRecents(login)
) {
  const unidentified = new Set(
    refusedArtifactIdsWithoutAddress(client).filter((id) => {
      const [refusedAt, readAt] = recentAccessFor(login, ["artifact", id]);
      return readAt <= refusedAt;
    })
  );
  const remembered = refusedRecentAddresses.get(client);
  const addresses = new Map(
    remembered?.login === login
      ? [...remembered.addresses].filter(([, id]) => unidentified.has(id))
      : []
  );
  const rows = items.map((item) => {
    const keys = recentReadKeys(client, item);
    const address = keys.find(([kind]) => kind === "artifact-ref")?.[1];
    const id = keys.find(([kind]) => kind === "artifact")?.[1];
    if (typeof address === "string" && typeof id === "string" && unidentified.has(id)) {
      addresses.set(address, id);
    }
    return { address, id, item, keys };
  });
  const identified = new Set(addresses.values());
  const hideUnidentified = [...unidentified].some((id) => !identified.has(id));
  const readable = rows.flatMap(({ address, id, item, keys }) => {
    if (refused(keys)) return [];
    if (typeof address === "string" && id === undefined) {
      if (addresses.has(address)) return [];
      if (hideUnidentified && item.label !== "Document") {
        return [{ label: "Document", path: item.path }];
      }
    }
    return [item];
  });
  return { addresses, items, readable };
}

function subscribeRecentRows(changed: () => void): () => void {
  window.addEventListener("storage", changed);
  window.addEventListener(recentRowsChanged, changed);
  return () => {
    window.removeEventListener("storage", changed);
    window.removeEventListener(recentRowsChanged, changed);
  };
}

export function useReadableRecents(
  login: string | undefined,
  enabled = true
): readonly RecentItem[] {
  const client = useQueryClient();
  const refused = useRefusedReads();
  const stored = useSyncExternalStore(subscribeRecentRows, () =>
    enabled && login !== undefined ? window.localStorage.getItem(storageKey(login)) : null
  );
  return useMemo(() => {
    if (login === undefined || stored === null) return [];
    const items = storedItems(stored).slice(0, RECENT_LIMIT);
    return checkRecents(
      client,
      login,
      (keys) => refused(keys) || keys.some((key) => sharedRefusal(login, key)),
      items
    ).readable;
  }, [client, login, refused, stored]);
}

function watchRecentAccess(client: QueryClient, login: string | undefined) {
  const answers = new Map<string, number>();
  const canRecord = (item: RecentItem): boolean =>
    login !== undefined &&
    recentReadKeys(client, item).every((read) => {
      const identity = recentIdentity(read);
      if (identity === undefined) return true;
      const [refusedAt, readAt] = readRecentAccess(`${accessPrefix(login)}${identity}`);
      return refusedAt === 0 || (readAt > refusedAt && (answers.get(identity) ?? 0) > refusedAt);
    });

  const subscribe = (changed: () => void): (() => void) => {
    if (login === undefined) return () => {};
    const prefix = accessPrefix(login);
    const purge = () => {
      const { addresses, items, readable } = checkRecents(client, login, (keys) =>
        keys.some((key) => {
          const [refusedAt, readAt] = recentAccessFor(login, key);
          return refusedAt > 0 ? refusedAt >= readAt : knownReadRefusal(client, key);
        })
      );
      if (addresses.size > 0) refusedRecentAddresses.set(client, { addresses, login });
      else refusedRecentAddresses.delete(client);
      if (readable.length !== items.length || readable.some((entry, at) => entry !== items[at])) {
        saveRecents(login, readable);
      }
    };
    const stop = subscribeReadAccess(client, ({ at, refused, keys }) => {
      if (client.getQueryData(whoAmIQuery().queryKey)?.login !== login) return;
      for (const read of keys) {
        const identity = recentIdentity(read);
        if (identity === undefined) continue;
        const key = `${prefix}${identity}`;
        const [refusedAt, readAt] = readRecentAccess(key);
        if (!refused) answers.set(identity, Math.max(at, answers.get(identity) ?? 0));
        try {
          if (refused && at > refusedAt && at >= readAt) {
            window.localStorage.setItem(key, `${at}:${readAt}`);
          } else if (!refused && refusedAt > 0 && at > Math.max(refusedAt, readAt)) {
            window.localStorage.setItem(key, `${refusedAt}:${at}`);
          }
        } catch {}
      }
      if (refused) purge();
      changed();
    });
    purge();
    const storageChanged = ({ key }: StorageEvent) => {
      if (key === null || key === storageKey(login) || key.startsWith(prefix)) {
        purge();
        changed();
      }
    };
    window.addEventListener("storage", storageChanged);
    return () => {
      stop();
      window.removeEventListener("storage", storageChanged);
    };
  };
  return { canRecord, subscribe };
}

const titleOf = (issue: IssueDetails): string => issue.title;
const documentIdentity = ({ id, name }: Artifact) => ({ id, name });

export function useRecordRecents(): void {
  const client = useQueryClient();
  const refused = useRefusedReads();
  const login = useQuery(whoAmIQuery()).data?.login;
  const address = usePageAddress();
  const newPage = useIssuePageChoice()[0] === "outline";
  const here = useThreadsHere(address.pathname, address.search);
  const issueRoute = here.unknownToShell
    ? undefined
    : parseIssuePath(address.pathname, address.search);
  const issueKey = issueRoute?.key;
  const undecided = here.undecided;
  const documentRoute = documentRouteOf(address.pathname, address.search);
  const issueTitle = useQuery({
    ...issueQuery(issueKey, newPage),
    enabled: issueKey !== undefined,
    select: titleOf,
  }).data;
  const document = useQuery({
    ...projectArtifactQuery(documentRoute),
    select: documentIdentity,
  }).data;
  const documentProject = documentRoute?.project;
  const documentSlug = documentRoute?.slug;
  const item = useMemo<RecentItem | undefined>(() => {
    if (issueKey !== undefined) {
      if (undecided) return undefined;
      return {
        label: issueTitle === undefined ? issueKey : `${issueKey} ${issueTitle}`,
        path: buildIssuePath({ key: issueKey, kind: "issue" }),
      };
    }
    if (document === undefined || documentProject === undefined || documentSlug === undefined) {
      return undefined;
    }
    return {
      documentId: document.id,
      label: document.name,
      path: buildProjectPath({
        kind: "document",
        project: documentProject,
        slug: documentSlug,
      }),
    };
  }, [document, documentProject, documentSlug, issueKey, issueTitle, undecided]);
  const itemRefused = item !== undefined && refused(recentReadKeys(client, item));

  const access = useMemo(() => watchRecentAccess(client, login), [client, login]);
  const canRecord = useSyncExternalStore(
    access.subscribe,
    () => item !== undefined && !itemRefused && access.canRecord(item)
  );

  useEffect(() => {
    if (canRecord && login !== undefined && item !== undefined && access.canRecord(item)) {
      recordRecent(client, login, item);
    }
  }, [access, canRecord, client, item, login]);
}
