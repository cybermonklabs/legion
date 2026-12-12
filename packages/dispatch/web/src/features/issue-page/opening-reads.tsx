import {
  hashKey,
  type QueryClient,
  type QueryKey,
  type UseQueryOptions,
  useQuery,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";

/** Builds an opening query without fetching, retaining its observer options' original key type. */
export function prepareQuery<TQueryFnData, TError, TData, TQueryKey extends QueryKey>(
  client: QueryClient,
  options: UseQueryOptions<TQueryFnData, TError, TData, TQueryKey>
): void {
  client
    .getQueryCache()
    .build<TQueryFnData, TError, TQueryFnData, TQueryKey>(
      client,
      client.defaultQueryOptions(options)
    );
}

/**
 * Mounts one active read observer once its row is drawn, adopting an opening request's answer or
 * failure without sending a second mount fetch (`openingReads`), then releases that claim after
 * the observer's subscription effect. Mounting a fresh observer avoids `shouldFetchOptionally`,
 * which ignores `retryOnMount` when a disabled observer turns enabled; keeping it in its own
 * child also leaves its parent unsubscribed from a separate `QueriesObserver`.
 */
export function AdoptedRead<TQueryFnData, TError, TData, TQueryKey extends QueryKey>({
  openingReads,
  query,
}: {
  openingReads: Set<string>;
  query: UseQueryOptions<TQueryFnData, TError, TData, TQueryKey>;
}): null {
  // Capture for this keyed mount: a sibling can release the same hash before we subscribe.
  const [readOnMount] = useState(() => !openingReads.has(hashKey(query.queryKey)));
  useQuery({
    ...query,
    notifyOnChangeProps: [],
    ...(readOnMount ? {} : { refetchOnMount: false, retryOnMount: false }),
  });
  useEffect(() => {
    openingReads.delete(hashKey(query.queryKey));
  }, [openingReads, query.queryKey]);
  return null;
}
