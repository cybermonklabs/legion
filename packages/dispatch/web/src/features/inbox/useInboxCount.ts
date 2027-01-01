import type { CredentialPendingRow } from "@legion/contracts";
import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import type { MeInboxCounts } from "@legion/contracts/dispatch-api-v2";
import {
  hashKey,
  type NotifyOnChangeProps,
  useIsFetching,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useContext, useSyncExternalStore } from "react";
import { UNSAFE_LocationContext } from "react-router-dom";
import {
  type CredentialRequests,
  credentialPendingQuery,
  credentialRequestsOf,
} from "../../api/credential-pending";
import { INBOX_WAITING_ON_ANYONE } from "../../api/inbox-one-read";
import { usePageRead } from "../../api/page-error";
import {
  inboxKey,
  inboxQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  sessionAskCountsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { isHuman, useIsHuman } from "../../hooks/useIsHuman";
import { routeIsInbox } from "../refs/page-routes";

const READER_ONLY = { refetchInterval: false, refetchOnMount: false } as const;

export function useSessionAskCounts(notifyOnChangeProps?: NotifyOnChangeProps) {
  return useQuery({ ...sessionAskCountsQuery(), enabled: useIsHuman(), notifyOnChangeProps });
}

export function inboxNumber(
  needsYou: number,
  credentialRequests: readonly Pick<CredentialPendingRow, "state">[]
): number {
  return needsYou + credentialRequests.filter(awaitsDecision).length;
}

function inboxCountOf(
  counts: MeInboxCounts | undefined,
  credentials: CredentialRequests
): number | undefined {
  if (counts === undefined || credentials.status !== "listed") return undefined;
  return inboxNumber(counts.needs_you, credentials.requests);
}

function useInboxListDrawn(): boolean {
  const client = useQueryClient();
  const pathname = useContext(UNSAFE_LocationContext)?.location.pathname;
  const subscribe = useCallback(
    (onChange: () => void) => {
      const watched = new Set([
        hashKey(inboxThreadsQuery().queryKey),
        hashKey(inboxQuery().queryKey),
        hashKey(inboxQuery(INBOX_WAITING_ON_ANYONE).queryKey),
        hashKey(myInboxCountQuery().queryKey),
      ]);
      return client.getQueryCache().subscribe((event) => {
        if (
          watched.has(event.query.queryHash) &&
          (event.type === "observerAdded" ||
            event.type === "observerRemoved" ||
            event.type === "observerOptionsUpdated" ||
            event.type === "added" ||
            event.type === "updated")
        ) {
          onChange();
        }
      });
    },
    [client]
  );
  return useSyncExternalStore(subscribe, () => {
    const cache = client.getQueryCache();
    const fetching = (queryKey: readonly unknown[]) =>
      cache.find({ exact: true, queryKey })?.isActive() === true;
    if (
      fetching(inboxThreadsQuery().queryKey) &&
      (fetching(inboxQuery().queryKey) || fetching(inboxQuery(INBOX_WAITING_ON_ANYONE).queryKey))
    ) {
      return true;
    }
    return (
      pathname !== undefined &&
      routeIsInbox(pathname) &&
      client.getQueryData(myInboxCountQuery().queryKey) === undefined
    );
  });
}

function useInboxReads(reader: Partial<typeof READER_ONLY> = {}) {
  const client = useQueryClient();
  const viewer = useQuery({ ...whoAmIQuery(), ...reader });
  const human = isHuman(viewer.data);
  const listDrawn = useInboxListDrawn();
  const counts = useQuery({
    ...myInboxCountQuery(client),
    enabled: human && !listDrawn,
    ...reader,
  });
  const { replaced } = usePageRead(myInboxCountQuery().queryKey, counts);
  const credentials = useQuery({ ...credentialPendingQuery(), ...reader });
  return { counts, credentials, needsYou: replaced ? undefined : counts.data, viewer };
}

export function useInboxCountReads(): void {
  useInboxReads();
}

export function useInboxCount(): number | undefined {
  const { credentials, needsYou } = useInboxReads(READER_ONLY);
  return inboxCountOf(needsYou, credentialRequestsOf(credentials));
}

export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const { counts, credentials, needsYou, viewer } = useInboxReads(READER_ONLY);
  const listFetching = useIsFetching({ queryKey: inboxKey }) > 0;
  const count = inboxCountOf(needsYou, credentialRequestsOf(credentials));
  const pending = viewer.isFetching || counts.isFetching || credentials.isFetching || listFetching;
  return { count, pending };
}
