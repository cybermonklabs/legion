import { environmentManager } from "@tanstack/react-query";

import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../api/query-client";

/** A query client built as `main.tsx` builds the page's: `DispatchQueryClient` with the page's
 *  defaults (`APP_QUERY_DEFAULTS`), for a row about how a query behaves under them - its freshness,
 *  its retries, its interval - where a query states only what differs from them. */
export function appQueryClient(): DispatchQueryClient {
  return new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
}

/** Runs `body` with TanStack told it runs in a browser, and gives the earlier answer back however
 *  `body` ends. Loaded before happy-dom, TanStack may take the page for a server and schedule no
 *  refetch interval at all, so a row about an interval runs inside this
 *  (`docs/solutions/dispatch-web/tanstack-runs-no-refetch-interval-…`). */
export async function inABrowser(body: () => Promise<void>): Promise<void> {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  try {
    await body();
  } finally {
    environmentManager.setIsServer(() => wasServer);
  }
}
