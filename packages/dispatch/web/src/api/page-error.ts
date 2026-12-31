import {
  hashKey,
  notifyManager,
  type Query,
  type QueryClient,
  QueryClientContext,
  type QueryKey,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useContext, useMemo, useState, useSyncExternalStore } from "react";

import { isNotOfferedYet, isReadRefusal } from "./client";
import {
  type FailedRead,
  failedRead,
  readRefusalRevision,
  subscribeManualReadAccess,
} from "./query-client";
import { isGitHubQuery, isLiveQuery, refreshQueries } from "./query-refresh";

export type ReadState = {
  readonly replaced: boolean;
} & (
  | { readonly kind: "loading" | "current"; readonly error?: undefined }
  | { readonly kind: "old" | "refused" | "failed"; readonly error: unknown }
);

function stateOf(failed: FailedRead | undefined, drawable: boolean): ReadState {
  if (failed === undefined) return { kind: drawable ? "current" : "loading", replaced: false };
  const { error, refused } = failed;
  if (refused) return { error, kind: "refused", replaced: true };
  return { error, kind: drawable ? "old" : "failed", replaced: !drawable };
}

export function hasAnswer({ kind }: ReadState): boolean {
  return kind === "current" || kind === "old";
}

export function readFailed(
  query: Pick<UseQueryResult, "errorUpdateCount" | "isError" | "isPending">
): boolean {
  return query.isError || (query.isPending && query.errorUpdateCount > 0);
}

export function useLastError(error: unknown): unknown {
  const [last, setLast] = useState(error);
  if (error != null && error !== last) setLast(error);
  return error ?? last;
}

export function readState(client: QueryClient, queryKey: QueryKey): ReadState {
  return stateOf(failedRead(client, queryKey), client.getQueryData(queryKey) !== undefined);
}

export function knownReadRefusal(client: QueryClient, queryKey: QueryKey): boolean {
  const failure = failedRead(client, queryKey);
  return failure?.refused === true && !isNotOfferedYet(failure.error);
}

export function useRefusedReads(): (keys: readonly QueryKey[]) => boolean {
  const client = useContext(QueryClientContext);
  const subscribe = useCallback(
    (changed: () => void) => {
      if (client === undefined) return () => {};
      const redraw = notifyManager.batchCalls(changed);
      let seen = readRefusalRevision(client);
      const accessChanged = () => {
        const current = readRefusalRevision(client);
        if (current === seen) return;
        seen = current;
        redraw();
      };
      const stopCache = client.getQueryCache().subscribe(accessChanged);
      const stopManual = subscribeManualReadAccess(client, accessChanged);
      return () => {
        stopCache();
        stopManual();
      };
    },
    [client]
  );
  const revision = useSyncExternalStore(subscribe, () =>
    client === undefined ? 0 : readRefusalRevision(client)
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: Consumers use the callback identity to recompute their projections when the read access revision changes.
  return useMemo(
    () => (keys: readonly QueryKey[]) =>
      client !== undefined && keys.some((key) => knownReadRefusal(client, key)),
    [client, revision]
  );
}

export function keptUntilFailed(queryClient: QueryClient, queryKey: QueryKey) {
  return <T>(before: T | undefined): T | undefined =>
    (queryClient.getQueryState(queryKey)?.errorUpdateCount ?? 0) > 0 ? undefined : before;
}

export function readUnansweredAgain(client: QueryClient): void {
  const unanswered = (query: Query) => {
    if (isGitHubQuery(query) || isLiveQuery(query)) return false;
    const { kind } = readState(client, query.queryKey);
    return kind === "old" || kind === "failed";
  };
  for (const query of client.getQueryCache().findAll({ predicate: unanswered })) {
    const again = () => refreshQueries(client, [{ exact: true, queryKey: query.queryKey }]);
    if (query.state.fetchStatus === "idle") again();
    else {
      void query.promise?.catch(() => {
        if (unanswered(query)) again();
      });
    }
  }
}

export function useStateNow(queryKey: QueryKey): () => ReadState {
  const client = useQueryClient();
  return () => readState(client, queryKey);
}

export function useReadState(queryKey: QueryKey | undefined): ReadState {
  const [state] = useReadStates([queryKey]);
  return state as ReadState;
}

type PageQuery = Pick<
  UseQueryResult<unknown, unknown>,
  "data" | "error" | "fetchStatus" | "refetch"
>;

export type PageRead = ReadState &
  Pick<PageQuery, "fetchStatus" | "refetch"> & {
    readonly ended: { readonly error: unknown };
    readonly hash: string;
    readonly stateNow: () => ReadState;
  };

export function usePageRead(queryKey: QueryKey, query: PageQuery): PageRead {
  const [read] = usePageReads([queryKey], [query]);
  return read as PageRead;
}

export function usePageReads(
  queryKeys: readonly QueryKey[],
  queries: readonly PageQuery[]
): readonly PageRead[] {
  const client = useQueryClient();
  useReadStates(queryKeys);
  return queries.map(({ data, error, fetchStatus, refetch }, at) => ({
    ...stateOf(failedRead(client, queryKeys[at] ?? []), data !== undefined),
    ended: { error },
    fetchStatus,
    hash: hashKey(queryKeys[at] ?? []),
    refetch,
    stateNow: () => readState(client, queryKeys[at] ?? []),
  }));
}

export function useReadStates(queryKeys: readonly (QueryKey | undefined)[]): readonly ReadState[] {
  const client = useQueryClient();
  const subscribe = useCallback(
    (changed: () => void) => {
      const redraw = notifyManager.batchCalls(changed);
      const stopManual = subscribeManualReadAccess(client, redraw);
      const stopCache = client.getQueryCache().subscribe((event) => {
        if (event.type !== "updated") return;
        if (
          event.action.type === "error" ||
          (event.action.type === "failed" && isReadRefusal(event.action.error)) ||
          event.action.type === "success"
        ) {
          redraw();
        }
      });
      return () => {
        stopCache();
        stopManual();
      };
    },
    [client]
  );
  const states = () => queryKeys.map((key) => readState(client, key ?? []));
  useSyncExternalStore(subscribe, () =>
    queryKeys
      .map((key) => {
        const failures = key && client.getQueryState(key)?.errorUpdateCount;
        const refusal = key && failedRead(client, key)?.refusalOrder;
        return `${readState(client, key ?? []).kind} ${failures} ${refusal}`;
      })
      .join()
  );
  return states();
}
