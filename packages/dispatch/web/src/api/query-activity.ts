import type { QueryClient } from "@tanstack/react-query";

import { heldEventRefreshes } from "./event-feed";
import { owedRefreshes } from "./query-refresh";

/** What the page still has to do before a load is done, as the browser rows read it
 *  (`expectQueriesSettled` in `e2e/traffic.ts`): reads in flight, writes in flight, refreshes owed
 *  and not started, and notifications the notify scheduler has queued and not yet told
 *  (`api/notify-scheduler.ts`), any of which can still start a read. */
export interface QueryActivity {
  fetching: number;
  mutating: number;
  /** The refreshes the live feed holds for its window (`api/event-feed.ts`) and the reads the
   *  refresh scheduler owes and holds back (`api/query-refresh.ts`): an event's reads stay owed,
   *  with nothing in flight, until the scheduler's one-a-second rule lets them start. */
  owed: number;
  scheduled: number;
}

declare global {
  interface Window {
    /** Set only in the build the browser targets serve (`main.tsx`); a deployed build has none. */
    __dispatchQueryActivity?: () => QueryActivity;
  }
}

/** Puts the reading of `client`'s activity and `scheduled`'s queue on the window. The app's entry
 *  calls it only in the build the browser targets serve (`__DISPATCH_BUILD__` is `bazel`), so a
 *  deployed build drops the call and this module with it; `build-checks.sh` holds that. */
export function exposeQueryActivity(client: QueryClient, scheduled: () => number): void {
  window.__dispatchQueryActivity = () => ({
    fetching: client.isFetching(),
    mutating: client.isMutating(),
    owed: heldEventRefreshes(client) + owedRefreshes(client),
    scheduled: scheduled(),
  });
}
