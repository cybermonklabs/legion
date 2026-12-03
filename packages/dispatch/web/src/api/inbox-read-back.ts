import type { QueryClient } from "@tanstack/react-query";

import { inboxQuery, inboxThreadsKey } from "./queries";

/** Waits for the legacy Inbox reads the write already asked for. The next task sees the write's
 * invalidations and any follow-up DispatchQueryClient queued behind a read already out. This
 * does not invalidate or refetch anything. The Send that waits on it has its own deadline. */
export async function inboxReadsBack(client: QueryClient): Promise<void> {
  const cache = client.getQueryCache();
  const asksKey = inboxQuery().queryKey;
  for (;;) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 0);
    await promise;
    const queries = [
      ...cache.findAll({ exact: true, fetchStatus: "fetching", queryKey: asksKey, type: "active" }),
      ...cache.findAll({ fetchStatus: "fetching", queryKey: inboxThreadsKey, type: "active" }),
    ];
    const out = queries.flatMap((query) => (query.promise === undefined ? [] : [query.promise]));
    if (out.length === 0) return;
    await Promise.allSettled(out);
  }
}
