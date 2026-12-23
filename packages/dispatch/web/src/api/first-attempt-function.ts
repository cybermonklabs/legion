import type { Query } from "@tanstack/react-query";

const firstRuns = new WeakMap<Promise<unknown>, object | undefined>();

export function firstAttemptFunction<F extends object>(query: Query | undefined, own: F): F {
  if (query?.promise === undefined) return own;
  const fetch = query.promise;
  if (!firstRuns.has(fetch)) {
    firstRuns.set(fetch, typeof query.meta?.referenceRead === "string" ? own : undefined);
  }
  return (firstRuns.get(fetch) as F | undefined) ?? own;
}
