import type { QueryClient } from "@tanstack/react-query";

import { owedRefreshes } from "./query-refresh";

declare const __DISPATCH_TEST_HOOKS__: boolean | undefined;
export const TEST_HOOKS: boolean =
  typeof __DISPATCH_TEST_HOOKS__ === "undefined" || __DISPATCH_TEST_HOOKS__ === true;

export interface QueryActivity {
  fetching: number;
  mutating: number;
  owed: number;
  scheduled: number;
}

declare global {
  interface Window {
    __dispatchObserveEventFeed?: (id?: string) => void;
    __dispatchQueryActivity?: () => QueryActivity;
  }
}

const feedsOf = new WeakMap<QueryClient, Set<() => number>>();

export function countHeldRefreshes(queryClient: QueryClient, holds: () => number): () => void {
  const feeds = feedsOf.get(queryClient) ?? new Set();
  feedsOf.set(queryClient, feeds);
  feeds.add(holds);
  return () => {
    feeds.delete(holds);
  };
}

function heldEventRefreshes(queryClient: QueryClient): number {
  let held = 0;
  for (const holds of feedsOf.get(queryClient) ?? []) held += holds();
  return held;
}

export function exposeQueryActivity(client: QueryClient, scheduled: () => number): void {
  window.__dispatchQueryActivity = () => ({
    fetching: client.isFetching(),
    mutating: client.isMutating(),
    owed: heldEventRefreshes(client) + owedRefreshes(client),
    scheduled: scheduled(),
  });
}
