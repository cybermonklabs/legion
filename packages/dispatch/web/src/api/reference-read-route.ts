import type { Query, QueryFunction } from "@tanstack/react-query";

/**
 * The function each fetch of a drawn reference's read runs, its retries included.
 *
 * TanStack keeps one set of options per query: the last any observer of its key wrote. Each
 * observer's render writes its own, a held or disabled observer's too (`QueryObserver.setOptions`),
 * and every attempt of a fetch, its retries among them, runs the function those options hold at
 * that moment. A page that gathers its reads gives its readers a function that sends the read
 * inside the page's read of several records (`readTogetherOptions`). Other surfaces read the same
 * key their own way, alone: the Conversation, a document landed on an ask, the Inbox's thread rows.
 * So a gathered reader's retry after its read of several failed would go out alone whenever such a
 * surface rendered after it. Here each fetch runs, for every attempt, the function its first
 * attempt ran.
 */

/** The function each fetch's first attempt ran, by the fetch: `Query.promise`, its retryer's
 *  promise, which a new fetch replaces before its first attempt and its retries keep. A refetch
 *  that cancels a fetch waiting to retry leaves the failure count as it was, so the count cannot
 *  tell a retry from a new fetch. Undefined for a fetch whose first attempt was no drawn
 *  reference's read. */
const firstRuns = new WeakMap<Promise<unknown>, QueryFunction | undefined>();

/** The function to run for this attempt of `query`'s fetch, where `own` is the function the
 *  query's options hold now: the one the fetch's first attempt ran, where that attempt was a
 *  drawn reference's read (`singleRead`). The first attempt decides it from the meta its
 *  options hold then, which are the starter's own (`Query.fetch` writes them): a later observer
 *  may write options that name no single read. */
export function referenceReadRoute(query: Query | undefined, own: QueryFunction): QueryFunction {
  const fetch = query?.promise;
  if (fetch === undefined) return own;
  if (!firstRuns.has(fetch)) {
    firstRuns.set(fetch, typeof query?.meta?.referenceRead === "string" ? own : undefined);
  }
  return firstRuns.get(fetch) ?? own;
}
