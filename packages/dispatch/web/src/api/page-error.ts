import {
  notifyManager,
  type QueryClient,
  type QueryKey,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useState, useSyncExternalStore } from "react";

import { type FailedRead, failedRead } from "./query-client";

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

/**
 * Whether the last read of `query` failed, also while it is asked again: `isError` is false as soon
 * as a first read is.
 */
export function readFailed(
  query: Pick<UseQueryResult, "data" | "errorUpdateCount" | "isError">
): boolean {
  return query.isError || (query.data === undefined && query.errorUpdateCount > 0);
}

/** `error`, and while its read is out again and has none, the last one: what an error says stays. */
export function useLastError(error: unknown): unknown {
  const [last, setLast] = useState(error);
  if (error != null && error !== last) setLast(error);
  return error ?? last;
}

export function readState(client: QueryClient, queryKey: QueryKey): ReadState {
  return stateOf(failedRead(client, queryKey), client.getQueryData(queryKey) !== undefined);
}

/** Asks for the state of a read at the moment of the call, for a control that leaves with its error. */
export function useStateNow(queryKey: QueryKey): () => ReadState {
  const client = useQueryClient();
  return () => readState(client, queryKey);
}

export function useReadState(queryKey: QueryKey | undefined): ReadState {
  const [state] = useStates([queryKey]);
  return state as ReadState;
}

type PageQuery = Pick<UseQueryResult, "data" | "fetchStatus" | "refetch"> & {
  readonly error: unknown;
};

export type PageRead = ReadState &
  Pick<UseQueryResult, "fetchStatus" | "refetch"> & {
    /** How the read ended last, where `error` is a refusal that still stands. */
    readonly ended: { readonly error: unknown };
    /** The state at the moment of the call, for a control that leaves with its error. */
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
  useStates(queryKeys);
  return queries.map(({ data, error, fetchStatus, refetch }, at) => ({
    ...stateOf(failedRead(client, queryKeys[at] ?? []), data !== undefined),
    ended: { error },
    fetchStatus,
    refetch,
    stateNow: () => readState(client, queryKeys[at] ?? []),
  }));
}

function useStates(queryKeys: readonly (QueryKey | undefined)[]): readonly ReadState[] {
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
