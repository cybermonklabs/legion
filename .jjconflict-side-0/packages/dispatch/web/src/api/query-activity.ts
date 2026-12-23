import type { QueryClient } from "@tanstack/react-query";

import { owedRefreshes } from "./query-refresh";

/** The test build's switch, which Vite writes in (`vite.config.ts`): `true` in a build made with
 *  `DISPATCH_TEST_HOOKS=1`, the switch the browser suite serves Dispatch under, and `false` in
 *  every other build, which then drops every hook keyed on it. Bun's unit tests are built by no
 *  Vite and define nothing, so they count as a test build. */
declare const __DISPATCH_TEST_HOOKS__: boolean | undefined;
export const TEST_HOOKS: boolean =
  typeof __DISPATCH_TEST_HOOKS__ === "undefined" || __DISPATCH_TEST_HOOKS__ === true;

/** What the page still has to do before a load is done, as the browser rows read it
 *  (`expectQueriesSettled` in `e2e/traffic.ts`): reads in flight, writes in flight, refreshes owed
 *  and not yet paid by an answer, and notifications the notify scheduler has queued and not yet
 *  told (`api/notify-scheduler.ts`), any of which can still start a read. */
export interface QueryActivity {
  fetching: number;
  mutating: number;
  /** The refreshes the live feed holds for its window (`heldEventRefreshes`) and the reads the
   *  refresh scheduler owes (`api/query-refresh.ts`): an event's reads stay owed until the answer
   *  of a fetch begun after the event lands, while the one-a-second rule holds that fetch back
   *  with nothing in flight and while it is out. */
  owed: number;
  scheduled: number;
}

declare global {
  interface Window {
    /** Set only in the test build (`main.tsx`); every other build has none. */
    __dispatchQueryActivity?: () => QueryActivity;
  }
}

/** Each client's live feeds, each as its count of the refreshes it holds (`useEventFeed`). */
const feedsOf = new WeakMap<QueryClient, Set<() => number>>();

/** Counts `holds`, one live feed's count of the refreshes it holds, among `queryClient`'s, until
 *  the returned function is called. `useEventFeed` calls it only in the test build. */
export function countHeldRefreshes(queryClient: QueryClient, holds: () => number): () => void {
  const feeds = feedsOf.get(queryClient) ?? new Set();
  feedsOf.set(queryClient, feeds);
  feeds.add(holds);
  return () => {
    feeds.delete(holds);
  };
}

/**
 * How many refreshes the live feeds of `queryClient` hold and have not handed to the refresh
 * scheduler (`api/query-refresh.ts`): a batch of events waiting out its window, and a whole-cache
 * refresh waiting out its throttle. Each asks for reads with no further event.
 */
export function heldEventRefreshes(queryClient: QueryClient): number {
  let held = 0;
  for (const holds of feedsOf.get(queryClient) ?? []) held += holds();
  return held;
}

/** Puts the reading of `client`'s activity and `scheduled`'s queue on the window. The app's entry
 *  calls it only where `TEST_HOOKS` is true, so every other build drops the call and the reading
 *  with it; `build-checks.sh` holds that for the window property. */
export function exposeQueryActivity(client: QueryClient, scheduled: () => number): void {
  window.__dispatchQueryActivity = () => ({
    fetching: client.isFetching(),
    mutating: client.isMutating(),
    owed: heldEventRefreshes(client) + owedRefreshes(client),
    scheduled: scheduled(),
  });
}
