import type { Query } from "@tanstack/react-query";

/** The function each fetch's first attempt ran, by the fetch: `Query.promise`, its retryer's
 *  promise, which the attempts of one fetch share and a new fetch replaces before its first
 *  attempt. Undefined for a fetch whose first attempt was no drawn reference's read. */
const firstRuns = new WeakMap<Promise<unknown>, object | undefined>();

/**
 * The function this attempt of `query`'s fetch runs, where `own` is the function the query's
 * options hold now. TanStack runs every attempt of a fetch, its retries among them, with the
 * options that an observer of the key wrote last, and two observers of one key can read it two
 * ways: a page that gathers its reads sends the read in the page's read of several records
 * (`readTogetherOptions`), another reader sends it alone. So the first attempt of a fetch of a
 * drawn reference's read (`singleRead`) fixes the function that every later attempt of the fetch
 * runs, and a gathered reader's retry stays in the page's reads whoever rendered since. The first
 * attempt decides from the options written last when it runs: the starter's, where an observer
 * starts the fetch and the attempt runs at once (`Query.fetch` writes them), and otherwise those of
 * whichever observer wrote last, as for a fetch no observer starts or one that waited offline
 * before its first attempt. A fetch whose first attempt names no single read fixes nothing, and
 * each of its attempts runs `own`.
 */
export function firstAttemptFunction<F extends object>(query: Query | undefined, own: F): F {
  if (query?.promise === undefined) return own;
  const fetch = query.promise;
  if (!firstRuns.has(fetch)) {
    firstRuns.set(fetch, typeof query.meta?.referenceRead === "string" ? own : undefined);
  }
  return (firstRuns.get(fetch) as F | undefined) ?? own;
}
