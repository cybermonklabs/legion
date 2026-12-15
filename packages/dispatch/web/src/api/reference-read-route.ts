import type { Query, QueryFunction } from "@tanstack/react-query";

/**
 * The route a drawn reference's read takes, chosen once for each fetch.
 *
 * TanStack keeps one set of options per query: the last any observer of its key wrote. Each
 * observer's render writes its own, a held or disabled observer's too (`QueryObserver.setOptions`),
 * and a fetch's every attempt, its retries among them, runs the function those options hold at
 * that moment. A page that gathers its reads gives its readers a function that sends the read
 * inside the page's read of several records (`readTogetherOptions`). A surface that keeps its own
 * reads - the Conversation, a landing on an ask, the Inbox's thread rows - gives the same key the
 * function that sends it alone. So which observer rendered last would decide how a retry, an
 * event's refresh or the refresh after a gap in the feed goes out.
 *
 * Here the first attempt of each fetch chooses its route, and that fetch's retries run it.
 * `DispatchQueryClient.defaultQueryOptions` routes every function of a query whose single read
 * is named (`singleRead`).
 */

/** A page's loader of reads gathered together (`ReadsTogether.read`). */
export interface ReferenceReadLoader {
  read(path: string, enables: boolean, refresh: boolean): Promise<unknown>;
}

/** The loader a gathered function sends its read through, and that read. */
export interface GatheredRead {
  readonly enables: boolean;
  readonly loader: ReferenceReadLoader;
  readonly path: string;
}

/** Each function that sends its read through a page's loader, and every wrapper of one. */
const gathered = new WeakMap<object, GatheredRead>();

/** The route each query's current fetch chose at its first attempt. */
const routes = new WeakMap<Query, QueryFunction>();

/** Records that `fn` sends `read` through a page's loader, and answers `fn`. */
export function markGathered<F extends object>(fn: F, read: GatheredRead): F {
  gathered.set(fn, read);
  return fn;
}

/** Records that `wrapper`, which calls `fn`, is gathered where `fn` is: an observer carries the
 *  wrapper (`DispatchQueryClient.defaultQueryOptions`), and the route finds a reader by it. */
export function wrapsGathered(wrapper: object, fn: object): void {
  const read = gathered.get(fn);
  if (read !== undefined) gathered.set(wrapper, read);
}

/** Whether `observer` asks its read (`enabled`, a value or a function of the query). */
function enabled(observer: Query["observers"][number], query: Query): boolean {
  const asked = observer.options.enabled;
  return (typeof asked === "function" ? asked(query) : asked) !== false;
}

/** The first attempt's route: a gathered function's own, so the page's reader keeps its rules;
 *  else, where a subscribed reader that asks the read gathers it, that reader's loader; else
 *  `own`, the read sent alone. A held observer is not subscribed (`ReferenceReadsHeld`), so it is
 *  no reader here. */
function firstRoute(query: Query, own: QueryFunction): QueryFunction {
  if (gathered.has(own)) return own;
  // A page has one loader, one `PageReadTogether` for each address; were two readers live, the
  // first is taken.
  const reader = query.observers.find(
    (observer) => gathered.has(observer.options.queryFn as object) && enabled(observer, query)
  );
  const read = reader === undefined ? undefined : gathered.get(reader.options.queryFn as object);
  if (read === undefined) return own;
  // As a refresh, it goes at the loader's next flush and no reader's hold keeps it back. It waits
  // for the page's open and its first-wave pause, as the gathered reader's own read of this key
  // does, and a loader that has closed sends it at once (`ReadsTogether.close`).
  return () => read.loader.read(read.path, read.enables, true);
}

/**
 * The function to run for this attempt of `query`'s fetch, whose own function is `own`. A fetch
 * resets the query's failure count, and each failed attempt raises it, so a count above zero is a
 * retry of the fetch whose route is kept. Every other attempt chooses afresh (`firstRoute`).
 */
export function referenceReadRoute(query: Query | undefined, own: QueryFunction): QueryFunction {
  if (query === undefined || typeof query.meta?.referenceRead !== "string") return own;
  if (query.state.fetchFailureCount > 0) {
    const kept = routes.get(query);
    if (kept !== undefined) return kept;
  }
  const route = firstRoute(query, own);
  routes.set(query, route);
  return route;
}
