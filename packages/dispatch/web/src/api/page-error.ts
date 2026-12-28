import {
  hashKey,
  notifyManager,
  type QueryClient,
  type QueryKey,
  type QueryObserverLoadingErrorResult,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { isReadRefusal } from "./client";
import { endedUnanswered, refusalStands } from "./query-client";

/**
 * Whether the error of the read of `queryKey` takes the place of what a page draws from it: where
 * there is nothing to draw, and from Dispatch's refusal of the read until a read succeeds. A page
 * keeps what it draws through a later read that ended with no answer, under a `RefreshFailed` line.
 * Where a refusal stands after a write merged its answer into the data, the query's `error` is null.
 */
export function errorReplaces<TData, TError>(
  client: QueryClient,
  queryKey: QueryKey,
  query: UseQueryResult<TData, TError>
): query is QueryObserverLoadingErrorResult<TData, TError> {
  return (
    refusalStands(client, queryKey) ||
    (query.isError && (query.data === undefined || isReadRefusal(query.error)))
  );
}

/**
 * `errorReplaces` for the reads of `queryKey`, which is the key the page's own query has. It draws
 * the page again when a refusal comes to stand, which another read of the same item can cause while
 * the page's own query does not change.
 */
export function useErrorReplaces(queryKey: QueryKey) {
  const client = useQueryClient();
  useRefusalStands(queryKey);
  return <TData, TError>(
    query: UseQueryResult<TData, TError>
  ): query is QueryObserverLoadingErrorResult<TData, TError> =>
    errorReplaces(client, queryKey, query);
}

/** `refusalStands` for the read of `queryKey`, drawn again when a refusal comes to stand or ends. */
export function useRefusalStands(queryKey: QueryKey): boolean {
  return useReadState((client) => refusalStands(client, queryKey));
}

/**
 * Whether what the read of `queryKey` holds may be old, because its last read ended with no answer.
 * A write that names no version of what it acts on is refused meanwhile.
 */
export function useMayBeOld(queryKey: QueryKey | undefined): boolean {
  return useReadState((client) => {
    const query = queryKey && client.getQueryCache().get(hashKey(queryKey));
    return query !== undefined && endedUnanswered(query);
  });
}

function useReadState(state: (client: QueryClient) => boolean): boolean {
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
  return useSyncExternalStore(subscribe, () => state(client));
}
