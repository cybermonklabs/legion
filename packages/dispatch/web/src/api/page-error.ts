import {
  notifyManager,
  type QueryClient,
  type QueryKey,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { type FailedRead, failedRead } from "./query-client";

/**
 * What a reader sees of a read, by how it last ended.
 *
 * - `loading`: the first read is still out.
 * - `current`: the last read answered.
 * - `old`: the last read got no answer. A page keeps what it draws, under a `RefreshFailed` line.
 * - `refused`: Dispatch refused the read, or another read of the same item, and this one has not
 *   succeeded since. The refusal's own error takes the page's place, since the reader may have lost
 *   access.
 * - `failed`: the last read got no answer, and there is nothing to draw but its error.
 *
 * Only a read changes the state. A write's answer or a live event that is put into the data does
 * not, but data from elsewhere gives a `failed` read something to draw.
 */
export type ReadState = {
  /** Whether the error takes the place of what a page draws from the read. */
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

/** The state of the read of `queryKey`, as its query holds it now. */
export function readState(client: QueryClient, queryKey: QueryKey): ReadState {
  return stateOf(failedRead(client, queryKey), client.getQueryData(queryKey) !== undefined);
}

/** `readState`, drawn again when it changes. No key is no read. */
export function useReadState(queryKey: QueryKey | undefined): ReadState {
  const [state] = useStates([queryKey]);
  return state as ReadState;
}

/** The parts of a page's own query that its error and its `RefreshFailed` line need. */
export type PageRead = ReadState & Pick<UseQueryResult, "fetchStatus" | "refetch">;

/** The read of `queryKey` for a page that draws `query`, which is the query of that key. */
export function usePageRead(
  queryKey: QueryKey,
  query: Pick<UseQueryResult, "data" | "fetchStatus" | "refetch">
): PageRead {
  const [read] = usePageReads([queryKey], [query]);
  return read as PageRead;
}

/** `usePageRead` for a page that draws several queries, each with its key at the same place. */
export function usePageReads(
  queryKeys: readonly QueryKey[],
  queries: readonly Pick<UseQueryResult, "data" | "fetchStatus" | "refetch">[]
): readonly PageRead[] {
  const client = useQueryClient();
  useStates(queryKeys);
  return queries.map(({ data, fetchStatus, refetch }, at) => ({
    ...stateOf(failedRead(client, queryKeys[at] ?? []), data !== undefined),
    fetchStatus,
    refetch,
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
