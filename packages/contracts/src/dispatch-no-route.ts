/**
 * How a client retries a request that a Dispatch process answered with no route, as happens while
 * a release rolls out.
 *
 * Nothing here may import a value from a module that builds a schema: `dispatch-constants.ts`
 * re-exports this module, and the Dispatch dashboard loads that module without zod.
 */

/** How the message of a Dispatch process's `404 NOT_FOUND` starts when the process has no route for
 *  the request ("no route for GET /api/v1/…"). While a release rolls out, two builds of Dispatch
 *  answer, and the older one answers this way for a route only the newer one serves. No handler
 *  ran, so a client may send the request again whatever its method. A `404 NOT_FOUND` for a
 *  resource the server does not know says "not found" instead. */
export const NO_ROUTE_MESSAGE_PREFIX = "no route for ";

/** The waits before each new attempt of a request a Dispatch process answered with no route. Each
 *  wait is jittered by ±25 % (`jitteredDelay`), so the attempts of many clients spread out, and
 *  each attempt may reach another process. */
export const NO_ROUTE_RETRY_DELAYS_MS: readonly number[] = [1_000, 2_000, 4_000];

/** What a client says when every attempt of a request met a Dispatch process with no route for it. */
export const NO_ROUTE_ROLLING_RELEASE_MESSAGE =
  "The Dispatch process that answered does not offer this action yet, because a new release of " +
  "Dispatch is in progress. Try again in one minute.";

/** Waits `ms` milliseconds, or until `signal` aborts. A client takes one so that a test does not
 *  wait. */
export type Sleep = (ms: number, signal?: AbortSignal | null) => Promise<void>;

/** The `Sleep` a client waits with when its caller gives none: a timer. When `signal` aborts,
 *  before or during the wait, the wait rejects at once with the signal's reason, so an aborted
 *  request sends nothing more. */
export const sleep: Sleep = (ms, signal) => {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  if (signal?.aborted) {
    reject(signal.reason);
    return promise;
  }
  const abort = () => {
    clearTimeout(timer);
    reject(signal?.reason);
  };
  const timer = setTimeout(() => {
    signal?.removeEventListener("abort", abort);
    resolve();
  }, ms);
  signal?.addEventListener("abort", abort, { once: true });
  return promise;
};

/** `ms` jittered by ±25 %: a wait of `NO_ROUTE_RETRY_DELAYS_MS`, as a client waits it
 *  (`retryNoRoute`, and the Dispatch write client's own loop). */
export function jitteredDelay(ms: number): number {
  return ms * (0.75 + Math.random() * 0.5);
}

/**
 * Runs `attempt` until a Dispatch process that serves the route answers. An attempt `isNoRoute`
 * recognises is made again after each of `NO_ROUTE_RETRY_DELAYS_MS`, jittered (`jitteredDelay`)
 * and waited with `options.sleep` (a timer, `sleep`, when the caller names none): while a release
 * rolls out, two builds of Dispatch answer, and the next attempt may reach the build that serves
 * the route. No handler ran, so this is safe for every method, and every attempt is the same
 * request. After the last attempt it throws what `options.exhausted` builds, which is the
 * caller's own error for `NO_ROUTE_ROLLING_RELEASE_MESSAGE`. Anything else `attempt` throws is
 * thrown on at once, and an abort of `options.signal` during a wait rejects with the abort's
 * reason, so nothing more is sent.
 */
export async function retryNoRoute<T>(
  attempt: () => Promise<T>,
  isNoRoute: (error: unknown) => boolean,
  options: {
    readonly exhausted: () => Error;
    readonly sleep?: Sleep;
    readonly signal?: AbortSignal | null;
  }
): Promise<T> {
  const wait = options.sleep ?? sleep;
  for (const delay of [...NO_ROUTE_RETRY_DELAYS_MS, undefined]) {
    try {
      return await attempt();
    } catch (error) {
      if (!isNoRoute(error)) throw error;
      if (delay === undefined) break;
    }
    await wait(jitteredDelay(delay), options.signal);
  }
  throw options.exhausted();
}
