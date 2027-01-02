import {
  hashKey,
  notifyManager,
  type Query,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import type { PageQuery, PageRead, ReadState } from "../lib/page-read";
import { type FailedRead, failedRead, failureOf } from "./query-client";
import { isGitHubQuery, isLiveQuery, refreshQueries } from "./query-refresh";

export { type PageQuery, type PageRead, type ReadState, readFailed } from "../lib/page-read";

function stateOf(failed: FailedRead | undefined, drawable: boolean, keeps: boolean): ReadState {
  if (failed === undefined) return { kind: drawable ? "current" : "loading", replaced: false };
  const { error, nextPage, refused } = failed;
  if (refused && !nextPage && !(keeps && drawable))
    return { error, kind: "refused", replaced: true };
  return { error, kind: drawable ? "old" : "failed", replaced: !drawable };
}

export function hasAnswer({ kind }: ReadState): boolean {
  return kind === "current" || kind === "old";
}

export function readState(client: QueryClient, queryKey: QueryKey, keeps = false): ReadState {
  const drawable = client.getQueryData(queryKey) !== undefined;
  return stateOf(failedRead(client, queryKey), drawable, keeps);
}

export function keptUntilFailed(queryClient: QueryClient, queryKey: QueryKey) {
  return <T>(
    before: T | undefined,
    from: { readonly queryKey: QueryKey } | undefined
  ): T | undefined => {
    const failed = (queryClient.getQueryState(queryKey)?.errorUpdateCount ?? 0) > 0;
    const refused = from !== undefined && readState(queryClient, from.queryKey).kind === "refused";
    return failed || refused ? undefined : before;
  };
}

export function readUnansweredAgain(client: QueryClient): void {
  const unanswered = (query: Query) => {
    if (isGitHubQuery(query) || isLiveQuery(query)) return false;
    return failureOf(query)?.refused === false;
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

export function usePageRead(queryKey: QueryKey, query: PageQuery): PageRead {
  const [read] = usePageReads([queryKey], [query]);
  return read as PageRead;
}

export function useKeptRead(queryKey: QueryKey, query: PageQuery): PageRead {
  const [read] = useKeptReads([queryKey], [query]);
  return read as PageRead;
}

export function useKeptReads(
  queryKeys: readonly QueryKey[],
  queries: readonly PageQuery[]
): readonly PageRead[] {
  return usePageReads(queryKeys, queries, true);
}

export function usePageReads(
  queryKeys: readonly QueryKey[],
  queries: readonly PageQuery[],
  keeps = false
): readonly PageRead[] {
  const client = useQueryClient();
  useReadStates(queryKeys);
  return queries.map(({ data, error, fetchStatus, refetch }, at) => ({
    ...stateOf(failedRead(client, queryKeys[at] ?? []), data !== undefined, keeps),
    ended: { error },
    fetchStatus,
    hash: hashKey(queryKeys[at] ?? []),
    refetch,
    stateNow: () => readState(client, queryKeys[at] ?? [], keeps),
  }));
}

interface RowRead {
  readonly data: unknown;
  readonly error: unknown;
  readonly errorUpdateCount: number;
}

export type RowAnswer<Read extends RowRead> = Omit<Read, "data"> & {
  readonly data: Read["data"] | undefined;
};

export function useRowAnswers(
  queryKeys: readonly QueryKey[]
): <Read extends RowRead>(queryKey: QueryKey, read: Read) => RowAnswer<Read> {
  const client = useQueryClient();
  useReadStates(queryKeys);
  return (queryKey, read) => {
    const { error, kind } = readState(client, queryKey);
    if (kind !== "refused") return read;
    return {
      ...read,
      data: undefined,
      error: read.error ?? error,
      errorUpdateCount: Math.max(1, read.errorUpdateCount),
      ...("hasNextPage" in read ? { hasNextPage: false } : {}),
    };
  };
}

export function useRowAnswer<Read extends RowRead>(
  queryKey: QueryKey,
  read: Read
): RowAnswer<Read> {
  return useRowAnswers([queryKey])(queryKey, read);
}

export function useCachedReads(hashes: readonly string[]): readonly PageRead[] {
  const client = useQueryClient();
  const cache = client.getQueryCache();
  const named = JSON.stringify(hashes);
  const subscribe = useCallback(
    (changed: () => void) => {
      const redraw = notifyManager.batchCalls(changed);
      const watched = new Set<string>(JSON.parse(named));
      return cache.subscribe(({ query }) => {
        if (watched.has(query.queryHash)) redraw();
      });
    },
    [cache, named]
  );
  const queries = () =>
    hashes.flatMap((hash) => {
      const query = cache.get(hash);
      return query === undefined || failureOf(query)?.nextPage === true ? [] : [query];
    });
  useSyncExternalStore(subscribe, () =>
    queries()
      .map((query) => {
        const { errorUpdateCount, fetchStatus } = query.state;
        const { kind } = readState(client, query.queryKey);
        return `${query.queryHash} ${kind} ${fetchStatus} ${errorUpdateCount}`;
      })
      .join()
  );
  return queries().map((query) => ({
    ...readState(client, query.queryKey),
    ended: { error: query.state.error },
    fetchStatus: query.state.fetchStatus,
    hash: query.queryHash,
    refetch: () => query.fetch(undefined, { cancelRefetch: true }).catch(() => undefined),
    stateNow: () => readState(client, query.queryKey),
  }));
}

export function useReadStates(queryKeys: readonly (QueryKey | undefined)[]): readonly ReadState[] {
  const client = useQueryClient();
  const subscribe = useCallback(
    (changed: () => void) => {
      const redraw = notifyManager.batchCalls(changed);
      return client.getQueryCache().subscribe((event) => {
        if (event.type !== "updated") return;
        if (event.action.type === "error" || event.action.type === "success") redraw();
      });
    },
    [client]
  );
  const states = () => queryKeys.map((key) => readState(client, key ?? []));
  useSyncExternalStore(subscribe, () =>
    queryKeys
      .map((key) => {
        const failures = key && client.getQueryState(key)?.errorUpdateCount;
        return `${readState(client, key ?? []).kind} ${failures}`;
      })
      .join()
  );
  return states();
}
