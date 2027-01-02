import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import type { CredentialPendingRow } from "@legion/contracts/dispatch-api-v2";
import {
  infiniteQueryOptions,
  type QueryClient,
  queryOptions,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import { useMemo } from "react";
import { api } from "./client";
import { backgroundRead, readingAs } from "./read-purpose";

export const CREDENTIAL_POLL_INTERVAL_MS = 15_000;

export const credentialPendingKey = ["credential-pending"] as const;

function mayHaveBroker(answer: unknown): boolean {
  return answer !== null;
}

export const credentialPendingQuery = () =>
  infiniteQueryOptions({
    initialPageParam: undefined as string | undefined,
    queryKey: [...credentialPendingKey, "list"],
    queryFn: ({ pageParam }) => api.getCredentialPending(pageParam),
    enabled: (query) => mayHaveBroker(query.state.data?.pages[0]),
    getNextPageParam: (last) => last?.next,
    refetchInterval: (query) =>
      mayHaveBroker(query.state.data?.pages[0]) ? CREDENTIAL_POLL_INTERVAL_MS : false,
    refetchOnWindowFocus: "always",
  });

export const credentialWaitingCountQuery = () =>
  queryOptions({
    queryKey: [...credentialPendingKey, "waiting-count"],
    queryFn: () => api.getCredentialWaitingCount(),
    enabled: (query) => mayHaveBroker(query.state.data),
    refetchInterval: (query) =>
      mayHaveBroker(query.state.data) ? CREDENTIAL_POLL_INTERVAL_MS : false,
    refetchOnWindowFocus: "always",
  });

export const credentialOldestWaitingQuery = () =>
  queryOptions({
    queryKey: [...credentialPendingKey, "oldest-waiting"],
    queryFn: () => api.getCredentialOldestWaiting(),
    refetchInterval: CREDENTIAL_POLL_INTERVAL_MS,
    refetchOnWindowFocus: "always",
  });

export function useWaitingCredentialRequests(oldestDrawn: boolean) {
  const { data: count } = useQuery(credentialWaitingCountQuery());
  const waits = typeof count === "number" && count > 0;
  const { data: oldest } = useQuery({
    ...credentialOldestWaitingQuery(),
    enabled: oldestDrawn && waits,
  });
  if (typeof count !== "number") return count;
  return { count, oldest: waits ? (oldest ?? undefined) : undefined };
}

export function reaskHeldCredentialReads(queryClient: QueryClient): void {
  const count = credentialWaitingCountQuery();
  if (queryClient.getQueryData(count.queryKey) === null) {
    void readingAs(backgroundRead(), () => queryClient.prefetchQuery({ ...count, staleTime: 0 }));
  }
  const list = credentialPendingQuery();
  if (queryClient.getQueryData(list.queryKey)?.pages[0] !== null) return;
  const held = queryClient.getQueryCache().find({ exact: true, queryKey: list.queryKey });
  if (held !== undefined && held.getObserversCount() > 0) {
    void readingAs(backgroundRead(), () =>
      queryClient.prefetchInfiniteQuery({ ...list, staleTime: 0 })
    );
  } else {
    queryClient.removeQueries({ exact: true, queryKey: list.queryKey });
  }
}

interface NextCredentialRequests {
  readonly failed: boolean;
  readonly read: () => Promise<unknown>;
  readonly reading: boolean;
}

export interface CredentialRequests {
  next?: NextCredentialRequests | undefined;
  requests: readonly CredentialPendingRow[];
  status: "failed" | "listed" | "loading";
}

export function useCredentialRequests(): CredentialRequests {
  const list = useInfiniteQuery(credentialPendingQuery());
  const requests = useMemo(() => {
    const rows = new Map<string, CredentialPendingRow>();
    for (const page of list.data?.pages ?? []) {
      for (const row of page?.items ?? []) rows.set(row.record_id, row);
    }
    const listed = [...rows.values()];
    return [...listed.filter(awaitsDecision), ...listed.filter((row) => !awaitsDecision(row))];
  }, [list.data]);
  if (list.isPending) return { requests, status: "loading" };
  if (list.isLoadingError) return { requests, status: "failed" };
  return {
    next: list.hasNextPage
      ? {
          failed: list.isFetchNextPageError,
          read: () => list.fetchNextPage(),
          reading: list.isFetching,
        }
      : undefined,
    requests,
    status: "listed",
  };
}
