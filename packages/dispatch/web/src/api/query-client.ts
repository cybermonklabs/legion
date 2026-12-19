import {
  IDEMPOTENCY_KEY_TTL_MS,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
} from "@legion/contracts/dispatch-api-constants";
import {
  CancelledError,
  type DefaultError,
  type DefaultedQueryObserverOptions,
  type FetchQueryOptions,
  hashKey,
  notifyManager,
  type Query,
  type QueryCacheNotifyEvent,
  QueryClient,
  type QueryClientConfig,
  type QueryExecuteOptions,
  type QueryFunction,
  type QueryKey,
  type QueryObserverOptions,
  type QueryState,
  type RefetchOptions,
  type RefetchQueryFilters,
  type Updater,
} from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import {
  ApiError,
  api,
  isEventHeadUnavailable,
  isNotOfferedYet,
  isRetryableQueryError,
  isSearchTimeout,
  type WriteOnlyApiClient,
} from "./client";
import { firstAttemptFunction } from "./first-attempt-function";
import {
  BACKGROUND_READ,
  callerRead,
  fetchOut,
  promoteFetchOut,
  ReadPurposes,
  readFetchMeta,
  readInBackground,
  readingAs,
} from "./read-purpose";
import type { ReadRequestContext } from "./request-context";
import type { DispatchEvent } from "./types";

/** The wait before a failed read's retry when the server asked for none. */
export const QUERY_RETRY_DELAY_MS = 500;

/** The longest `Retry-After` a retry honours. With its jitter of up to as much again, a read
 *  refused by a proxy that answers a day (or more than `setTimeout` can hold) still retries within
 *  a minute rather than spinning with no error and no Retry for as long as it says. */
const RETRY_AFTER_CEILING_MS = 30_000;

/** The longest wait between two asks of a read that answers `EVENT_HEAD_UNAVAILABLE`: 500 ms,
 *  doubling, up to this. */
export const EVENT_HEAD_RETRY_CEILING_MS = 5_000;

/**
 * Whether a failed query is asked again (`retry` in `APP_QUERY_DEFAULTS`). A definitive outcome
 * (`isRetryableQueryError`) is not; everything else (a dropped connection, a 5xx) gets two quick
 * retries before the page shows an error. The sign-in check's `503 EVENT_HEAD_UNAVAILABLE` is
 * asked again for as long as it lasts: Dispatch answers it while an event write open since before
 * its restart keeps it from vouching for any event id, which can outlast two retries, and the
 * page opens on its own once it ends.
 */
export function queryRetry(failureCount: number, error: unknown): boolean {
  return isEventHeadUnavailable(error) || (failureCount < 2 && isRetryableQueryError(error));
}

/** A page read of an issue's thread lists is retried as every read is (`queryRetry`), but where
 *  the build that answered serves no page (`isNotOfferedYet`): one from before the pages answers
 *  the route's bare list while a release rolls out, which `queryRetry` would read twice more as a
 *  `404`, and a read again would reach the same build as likely as not. Only the Threads view's
 *  reads reject that list. The Conversation's read takes an older build's bare list as its one
 *  page (`conversation/conversation-comments.ts`) rather than rejecting it. */
export function pageRetry(failureCount: number, error: unknown): boolean {
  return !isNotOfferedYet(error) && queryRetry(failureCount, error);
}

/**
 * The wait before every query's retry (`retryDelay` in `APP_QUERY_DEFAULTS`). A server refusing
 * excess load (503 `OVERLOADED`, `DATABASE_BUSY` or `REQUEST_TIMEOUT`) says how long to stay away
 * in `Retry-After`: the retry waits that long, at most `RETRY_AFTER_CEILING_MS`, plus a random
 * share of it again, so the tabs it refused together do not all come back in the same instant,
 * and the whole wait stays under a minute. `EVENT_HEAD_UNAVAILABLE` waits 500 ms doubling to
 * `EVENT_HEAD_RETRY_CEILING_MS`. Any other failure waits 500 ms. `random` is a test seam;
 * TanStack calls this with the first two arguments.
 */
export function queryRetryDelay(
  failureCount: number,
  error: unknown,
  random: () => number = Math.random
): number {
  if (isEventHeadUnavailable(error)) {
    return Math.min(QUERY_RETRY_DELAY_MS * 2 ** failureCount, EVENT_HEAD_RETRY_CEILING_MS);
  }
  if (error instanceof ApiError && error.retryAfterMs !== undefined) {
    const retryAfterMs = Math.min(error.retryAfterMs, RETRY_AFTER_CEILING_MS);
    return retryAfterMs + Math.floor(random() * retryAfterMs);
  }
  return QUERY_RETRY_DELAY_MS;
}

/** The defaults every query of the page takes: `main.tsx` builds the page's client with them, and
 *  `appQueryClient` (`__tests__/app-query-client.ts`) a unit test's that needs the page's own
 *  behaviour. */
export const APP_QUERY_DEFAULTS = {
  // Two quick retries for a transient failure, none for a 401, and the sign-in check's
  // EVENT_HEAD_UNAVAILABLE for as long as it lasts (`queryRetry`), each after the wait a
  // server refusing excess load asks for (`Retry-After`, `queryRetryDelay`), or 500 ms.
  retry: queryRetry,
  retryDelay: queryRetryDelay,
  // The live socket's event feed is the source of freshness; a stale query still gets
  // invalidated the moment a relevant event arrives. This just avoids an unconditional
  // refetch-on-mount for data the feed keeps current.
  refetchOnWindowFocus: true,
  staleTime: 30_000,
} as const;

/** What `DispatchQueryClient` is made with: TanStack's own, and `api`, the client each query
 *  function's reader is bound from (`readerOf`, through its `reading`): the page's shared client
 *  unless a test gives its own. */
export interface DispatchQueryClientConfig extends QueryClientConfig {
  readonly api?: WriteOnlyApiClient;
}

/** The refetch a query waits to start once its fetch out settles (`DispatchQueryClient`'s
 *  `#refetch`): what it ends on, and what it reads for, which a person's call it is shared with
 *  sets. */
interface FollowUp {
  readonly ended: Promise<boolean>;
  read: ReadRequestContext;
}

/** Whether `event` ends a fetch of its query on an answer, data or an error, or takes the query
 *  out of the cache, where nothing draws it any more. A value put into the query
 *  (`setQueryData`, a manual success) answers no fetch, and neither does the state a cancel puts
 *  back (`setState`). */
function answersAFetch(event: QueryCacheNotifyEvent): boolean {
  if (event.type === "removed") return true;
  if (event.type !== "updated") return false;
  const { action } = event;
  return action.type === "error" || (action.type === "success" && action.manual !== true);
}

/**
 * Holds an idle search after a statement timeout, whether it failed or returned marked keyword hits.
 * TanStack retains cached hits during a fetch or after a failure. A local `setQueryData` sets
 * success but preserves the last fetch's failure reason, so a mark is held only without that reason.
 * A timeout error gets no retry (`queryRetry`). While held, the search also skips focus,
 * reconnect and interval fetches (`defaultQueryOptions`).
 * `DispatchQueryClient.refetchQueries`, and through it every invalidation, passes it by whether
 * or not anything renders it, and so does every refresh of the live feed (`refreshQueries` in
 * `query-refresh.ts`), which only marks it stale. Its `staleTime` is left as it was given, and a
 * failed fetch marks a query invalidated (TanStack's `error` action), so the query is stale and
 * what the reader does still asks: the bar's Retry, the palette opened again and the words typed,
 * which bring a new observer to the query, and the same words typed again, which bring the
 * observer back to it. New words or filters are another query. A post correction can write
 * a new copy of cached results without changing the last search outcome (`replaceQueryData`).
 * The correction keeps a held query stale so that a later deliberate search can fetch again.
 */
export function heldAfterSearchTimeout(query: {
  readonly state: Pick<
    QueryState<unknown, unknown>,
    "fetchFailureReason" | "data" | "status" | "fetchStatus"
  >;
}): boolean {
  return (
    isSearchTimeout(query.state.fetchFailureReason) ||
    (query.state.status === "success" &&
      query.state.fetchStatus === "idle" &&
      query.state.fetchFailureReason === null &&
      isMeaningTimeoutResult(query.state.data))
  );
}

function isMeaningTimeoutResult(data: unknown): boolean {
  return (
    data !== null &&
    typeof data === "object" &&
    "degraded" in data &&
    data.degraded === SEARCH_DEGRADED_MEANING_TIMEOUT
  );
}

/** `option`, a query's `refetchOnWindowFocus`, `refetchOnReconnect` or `refetchInterval`, as
 *  `defaultQueryOptions` hands it to every query, but `false` while the search is held
 *  (`heldAfterSearchTimeout`). */
function unlessHeldAfterSearchTimeout<Q extends Parameters<typeof heldAfterSearchTimeout>[0], V>(
  option: V | ((query: Q) => V)
): (query: Q) => V | false {
  return (query) => {
    if (heldAfterSearchTimeout(query)) return false;
    return typeof option === "function" ? (option as (query: Q) => V)(query) : option;
  };
}

/**
 * Dispatch's query client: TanStack's, except that no read ever has two requests in flight.
 * `refetchQueries` - and through it `invalidateQueries` and `resetQueries`, which TanStack routes
 * through this method - never cancels a running request. A query that is already fetching is
 * fetched once more when that fetch settles, so an invalidation a mutation makes mid-fetch still
 * ends on the answer composed after the write, and the first request is not left running on the
 * server with its answer thrown away. Calls for one query while it waits share that one follow-up
 * fetch. Every mutation's own `invalidateQueries` call keeps its shape. A refetch answers once the
 * fetch it waits on settles, but where a cancel ends that fetch and the query then has a newer
 * fetch running - the read `replaceQueryData` asks again in the same step as its cancel - the
 * refetch waits for that newer whole-query fetch, by the same rule (`#answered`). A replacing next-
 * or previous-page fetch cannot refresh held pages: one whole-query fetch follows it, for the
 * original read purpose, before the refetch answers. A hold over the read (`api/read-bound.ts`)
 * thus ends on an answer and not at the cancel. A bare cancel - a board move's
 * (`board-moves.ts`), an optimistic write's in its `onMutate` - starts no fetch. For a caller
 * whose hold over the read has a bound of its own (`waitingForPausedReads`) it is no answer
 * either: that refetch answers once a fetch of the query begun after the cancel answers
 * (`#answerAfter`), and the hold's bound ends the wait where none does. Every other refetch
 * answers at the cancel, as TanStack's does: a mutation that returns its invalidation from
 * `onSuccess` stays pending until it answers, and has no bound to end a wait for a fetch that
 * may never come. It also tells whoever listens each time a query calls its function
 * (`onAttempt`), holds back a read that a write's optimistic value stands in for until Dispatch
 * has taken that write (`holdBackReads`), and never sends again on its own a search that ran past
 * the server's bound (`heldAfterSearchTimeout`): `refetchQueries` passes such a query by, and its
 * focus, reconnect and interval options answer `false` for it.
 *
 * And it decides what each fetch reads for (`read-purpose.ts`, whose comment says how): each
 * query function is handed a client bound to its fetch's read (`readerOf`), made from `api` (the
 * page's shared client unless a test gives its own). A refetch it starts says the purpose of the
 * call that asked for it, and so does the refetch it holds behind a read already out, where a
 * person's call it shares with wins; `fetchQuery`, `prefetchQuery`, `ensureQueryData` and `query`
 * read for the call in progress, a person's unless the caller says otherwise (`readingAs`); and a
 * person's call that meets a background fetch of the query still out promotes it.
 */
export class DispatchQueryClient extends QueryClient {
  readonly #attempts = new Set<(queryHash: string) => void>();
  /** The refetch each query waits to start once its fetch out settles, and what it reads for. */
  readonly #followUps = new Map<string, FollowUp>();
  /** Every function `defaultQueryOptions` made, so that a wrapped function is never wrapped
   *  again. */
  readonly #told = new WeakSet<object>();
  readonly #purposes: ReadPurposes;

  constructor({ api: reads = api, ...config }: DispatchQueryClientConfig = {}) {
    super(config);
    this.#purposes = new ReadPurposes(this, reads);
  }

  /** Tells `listener` the hash of a query each time the query calls its function from now on:
   *  once for each attempt of a read - its first and each retry, which TanStack makes within one
   *  fetch - as the attempt starts, and once for each page an infinite query reads. */
  readonly onAttempt = (listener: (queryHash: string) => void): (() => void) => {
    this.#attempts.add(listener);
    return () => this.#attempts.delete(listener);
  };

  /** TanStack's defaults, with the query's function wrapped so that each call of it tells
   *  `onAttempt`'s listeners first, then adds to the context TanStack made for the call the read
   *  of the fetch it belongs to (`read-purpose.ts`: decided on the fetch's first call and kept for
   *  the fetch, so each retry and each page of it reads alike), and then waits while a write holds
   *  the query's reads (`holdBackReads`); the wrapper hands the function that same context and
   *  returns what the function returns, and a listener that throws fails no read. Each attempt
   *  runs the function `firstAttemptFunction` gives it. It reads nothing of the context but its
   *  key, never the `signal` TanStack counts a read of. `skipToken`, an absent function and a
   *  wrapped one are left as they are. Each observer's render passes a function of its own, so a
   *  wrapper is made for each call rather than kept. The query's `refetchOnWindowFocus`,
   *  `refetchOnReconnect` and `refetchInterval` answer `false` for a search that ran past its
   *  bound (`heldAfterSearchTimeout`). */
  override defaultQueryOptions<
    TQueryFnData = unknown,
    TError = DefaultError,
    TData = TQueryFnData,
    TQueryData = TQueryFnData,
    TQueryKey extends QueryKey = QueryKey,
    TPageParam = never,
  >(
    options:
      | QueryObserverOptions<TQueryFnData, TError, TData, TQueryData, TQueryKey, TPageParam>
      | DefaultedQueryObserverOptions<TQueryFnData, TError, TData, TQueryData, TQueryKey>
  ): DefaultedQueryObserverOptions<TQueryFnData, TError, TData, TQueryData, TQueryKey> {
    const defaulted = super.defaultQueryOptions(options);
    // An object already defaulted is this method's own, held when it was made.
    if (defaulted !== options) {
      // TanStack fetches on focus where it was given no `refetchOnWindowFocus` (`shouldFetchOn`).
      defaulted.refetchOnWindowFocus = unlessHeldAfterSearchTimeout(
        defaulted.refetchOnWindowFocus ?? true
      );
      defaulted.refetchOnReconnect = unlessHeldAfterSearchTimeout(defaulted.refetchOnReconnect);
      if (defaulted.refetchInterval) {
        defaulted.refetchInterval = unlessHeldAfterSearchTimeout(defaulted.refetchInterval);
      }
    }
    const { queryFn, queryHash } = defaulted;
    if (typeof queryFn !== "function" || this.#told.has(queryFn)) return defaulted;
    const telling: QueryFunction<TQueryFnData, TQueryKey> = (context) => {
      for (const listener of this.#attempts) {
        try {
          listener(queryHash);
        } catch (error) {
          queueMicrotask(() => {
            throw error;
          });
        }
      }
      this.#purposes.bind(this.getQueryCache().get(queryHash), context);
      const run = firstAttemptFunction(this.getQueryCache().get(queryHash), queryFn);
      const holds = readHolds.get(this);
      if (holds === undefined || !holdsRead(holds, context.queryKey)) return run(context);
      return holdEnded(holds, context).then(() => run(context));
    };
    this.#told.add(telling);
    // A fresh object is the parent's own copy, which no caller holds yet.
    if (defaulted === options) return { ...defaulted, queryFn: telling };
    defaulted.queryFn = telling;
    return defaulted;
  }

  override refetchQueries<TTaggedQueryKey extends QueryKey = QueryKey>(
    filters?: RefetchQueryFilters<TTaggedQueryKey>,
    options: RefetchOptions = {}
  ): Promise<void> {
    // Read in the call, which `waitingForPausedReads` marks for a caller whose hold over the read
    // has a bound of its own: for it a bare cancel is no answer (`#answerAfter`).
    const bounded = waitingForPaused.has(this);
    // What the refetches read for: the call in progress's, a person's unless it says otherwise.
    const read = this.#purposes.imperativeRead();
    const promises = notifyManager.batch(() =>
      this.getQueryCache()
        .findAll(filters)
        .filter(
          (query) => !query.isDisabled() && !query.isStatic() && !heldAfterSearchTimeout(query)
        )
        .map((query) => {
          const ended = this.#refetch(query, options, read, bounded);
          return bounded
            ? ended.then((cancelled) => (cancelled ? this.#answerAfter(query) : undefined))
            : ended;
        })
    );
    return Promise.all(promises).then(() => undefined);
  }

  /** TanStack's, reading for the call in progress (`readingAs`), a person's unless the caller says
   *  otherwise, and promoting for a person a background fetch of the query already out, which the
   *  call then joins. `prefetchQuery`, `ensureQueryData` and the infinite forms come here. */
  override fetchQuery<
    TQueryFnData,
    TError = DefaultError,
    TData = TQueryFnData,
    TQueryKey extends QueryKey = QueryKey,
    TPageParam = never,
  >(
    options: FetchQueryOptions<TQueryFnData, TError, TData, TQueryKey, TPageParam>
  ): Promise<TData> {
    return this.#imperatively(options.queryKey, () => super.fetchQuery(options));
  }

  /** TanStack's, read for the call in progress, as `fetchQuery` is. */
  override query<
    TQueryFnData,
    TError = DefaultError,
    TData = TQueryFnData,
    TQueryData = TQueryFnData,
    TQueryKey extends QueryKey = QueryKey,
    TPageParam = never,
  >(
    options: QueryExecuteOptions<TQueryFnData, TError, TData, TQueryData, TQueryKey, TPageParam>
  ): Promise<TData> {
    return this.#imperatively(options.queryKey, () => super.query(options));
  }

  /** Runs `fetch`, an imperative fetch of the query `queryKey` names, every fetch it starts taking
   *  the call in progress's read; a person's promotes the query's background fetch out first. */
  #imperatively<T>(queryKey: QueryKey, fetch: () => T): T {
    const read = this.#purposes.imperativeRead();
    if (read.purpose === "interactive") {
      const query = this.getQueryCache().find({ exact: true, queryKey });
      if (query !== undefined) this.#purposes.promote(query);
    }
    return this.#purposes.declaring(read, fetch);
  }

  /** Fetches `query` again for `read`, at once or once the fetch out settles (`refetchQueries`),
   *  and answers whether that ended at a bare cancel, one that left no fetch of the query running
   *  (`#answered`). A continuation waits for its follow-up even if the network paused the
   *  replacing page fetch: that page has not answered the original whole-query read. */
  #refetch(
    query: Query,
    options: RefetchOptions,
    read: ReadRequestContext,
    holdThroughPause: boolean
  ): Promise<boolean> {
    const running = fetchOut(query);
    if (running === undefined) {
      const fetched = query.fetch(undefined, {
        ...options,
        cancelRefetch: false,
        meta: readFetchMeta(read),
      });
      // `query.fetch` has made the fetch's retryer by now, and `query.promise` is its promise,
      // which a cancel rejects even where `fetched` then answers the data the cancel put back.
      const rethrow = options.throwOnError === true;
      const answered = this.#answered(query, query.promise ?? fetched, fetched, rethrow, () =>
        this.#refetch(query, options, read, true)
      );
      return rethrow ? answered : answered.catch(() => false);
    }
    // A person's call that meets the fetch out joins it: if it is a background read still waiting
    // to send, it is theirs now.
    if (read.purpose === "interactive") this.#purposes.promote(query);
    const hash = query.queryHash;
    let followUp = this.#followUps.get(hash);
    if (followUp === undefined) {
      const waiting: FollowUp = {
        ended: running
          .then(
            () => undefined,
            () => undefined
          )
          .then(() => {
            this.#followUps.delete(hash);
            // Removed while it waited (a sign-out, garbage collection): nothing renders it now. A
            // fetch waited on that answered a search past the server's bound is not followed up
            // either: such a search is never sent again on its own (`heldAfterSearchTimeout`).
            if (
              this.getQueryCache().get(hash) !== query ||
              query.isDisabled() ||
              query.isStatic() ||
              heldAfterSearchTimeout(query)
            ) {
              return false;
            }
            // Only a newer whole-query fetch can answer this call. A replacing page fetch must
            // settle before the whole-query follow-up, which keeps this call's read purpose.
            const newer = fetchOut(query);
            const continueRead = () => this.#refetch(query, options, waiting.read, true);
            if (newer !== undefined && query.state.fetchMeta?.fetchMore === undefined) {
              if (waiting.read.purpose === "interactive") this.#purposes.promote(query);
              return this.#answered(query, newer, newer, false, continueRead).catch(() => false);
            }
            return continueRead();
          }),
        read,
      };
      followUp = waiting;
      this.#followUps.set(hash, followUp);
    } else if (read.purpose === "interactive") {
      // Calls for one query while it waits share its one refetch, which a person's reads for.
      followUp.read = read;
    }
    // TanStack resolves a paused fetch's refetch at once rather than holding its caller until the
    // network returns; the follow-up still runs when it does. A caller reading again through
    // `waitingForPausedReads` is answered when that follow-up is, as for a query that was idle:
    // its hold has a bound of its own, so a read the network never answers still lets its
    // controls go (`api/read-bound.ts`).
    // A continuation after a replacing page fetch also waits through pause: that page has not
    // answered the original whole-query read.
    return query.state.fetchStatus === "paused" && !holdThroughPause
      ? Promise.resolve(false)
      : followUp.ended;
  }

  /** Whether `fetched`, a fetch of `query` whose request is `request`, ended at a bare cancel,
   *  once it settles: false where it answers, data or an error, which it rejects with where
   *  `rethrow` is set. Where a cancel ends that request and the query then has a newer fetch
   *  running, it waits for that newer whole-query fetch by the same rule. A replacing next- or
   *  previous-page fetch answers no refresh of held pages, so `continueRead` continues the original
   *  read after that page settles. A bare cancel leaves no fetch running and starts none. */
  #answered(
    query: Query,
    request: Promise<unknown>,
    fetched: Promise<unknown>,
    rethrow: boolean,
    continueRead: () => Promise<boolean>
  ): Promise<boolean> {
    return request.then(
      () => fetched.then(() => false),
      (error: unknown) => {
        if (!(error instanceof CancelledError)) return fetched.then(() => false);
        const newer = fetchOut(query);
        if (
          newer !== undefined &&
          newer !== request &&
          this.getQueryCache().get(query.queryHash) === query
        ) {
          // `fetched` rejects with the cancel where the query held no data; nothing reads it now.
          void fetched.catch(() => undefined);
          return query.state.fetchMeta?.fetchMore === undefined
            ? this.#answered(query, newer, newer, rethrow, continueRead)
            : continueRead();
        }
        // `fetched` answers the data the cancel put back, or rejects with the cancel where the
        // query held none.
        return fetched.then(
          () => true,
          (reason: unknown) => {
            if (rethrow) throw reason;
            return true;
          }
        );
      }
    );
  }

  /** Resolves once a fetch of `query` begun from now on answers (`answersAFetch`), or once the
   *  query is out of the cache: what the refetch of a caller whose hold has a bound of its own
   *  waits for once a bare cancel left no fetch of the query running (`refetchQueries`). A later
   *  fetch that a cancel gives up in its turn answers nothing, so the wait goes on past it, and
   *  the hold's bound ends it where no fetch answers. */
  #answerAfter(query: Query): Promise<void> {
    const cache = this.getQueryCache();
    if (cache.get(query.queryHash) !== query) return Promise.resolve();
    const { promise, resolve } = Promise.withResolvers<void>();
    const stop = cache.subscribe((event) => {
      if (event.query !== query || !answersAFetch(event)) return;
      stop();
      resolve();
    });
    return promise;
  }
}

/** The clients whose paused reads a caller is waiting on, while the call that reads them again
 *  runs (`waitingForPausedReads`). */
const waitingForPaused = new WeakSet<QueryClient>();

/**
 * Reads again through `read` - an `invalidateQueries` call, or anything that makes one - with a
 * fetch the network has paused waited on rather than answered at once, and a fetch a bare cancel
 * gave up waited past, and answers what `read` answered. A paused fetch has not answered any more
 * than a fetch that was idle has, and TanStack pauses either while the browser is offline; what
 * tells them apart is that TanStack resolves the refetch of a query already paused at once
 * (`DispatchQueryClient`'s `#refetch`). A fetch another press gives up with a cancel that asks
 * nothing - an optimistic write's in its `onMutate`, a board move's - has not answered either:
 * the read answers once a fetch of that query begun after the cancel answers (`#answerAfter`).
 *
 * It is for a caller whose hold over the read has a bound of its own (`api/read-bound.ts`'s
 * `readWithinBound`): the control it holds stays held until the read answers or that bound runs
 * out, so a read the network never answers, and one no later fetch answers, still lets it go.
 * Every other caller is answered at once for a query whose fetch the network had already paused,
 * and at the cancel for a fetch a bare cancel gave up. A query that was idle is fetched by the
 * read itself, for every caller, and a fetch the browser starts offline waits until the network
 * returns (`api/read-bound.ts`): a hold with no bound over such a read waits that long. `read`
 * runs at once, and the waiting covers the reads it starts in that one turn and no later ones.
 */
export function waitingForPausedReads<T>(client: QueryClient, read: () => T): T {
  waitingForPaused.add(client);
  try {
    return read();
  } finally {
    waitingForPaused.delete(client);
  }
}

/**
 * Reads again every query under `queryKey` (`invalidateQueries`), waiting on a fetch the network
 * has paused and past one a bare cancel gave up (`waitingForPausedReads`), and answers once that
 * read has. It is for a write that holds its control through the read its landing starts, under
 * a bound of its own (`useReadBound`'s `holdThrough`): a retry's read of an agent's conversation,
 * a Dismiss's read of the pending credentials, an Unfollow's or an Unsubscribe's read of an ask's
 * recipients, and a table action's read of the issues.
 */
export function invalidateWaitingForPaused(client: QueryClient, queryKey: QueryKey): Promise<void> {
  return waitingForPausedReads(client, () => client.invalidateQueries({ queryKey }));
}

/**
 * Reads who is signed in (`whoAmIQuery`) again for news that it may have changed, cancelling a
 * check still out first: that check was sent before the news and may name the person signed in
 * before, and an invalidation would wait for its answer rather than start another (TanStack's
 * client joins a fetch while the query has no data, and this one fetches again only after it), so
 * the page would be drawn for that person. The cancel takes effect at once, so the invalidation
 * after it starts a check of its own; a sign-out's `resetQueries` needs no cancel, since a reset
 * drops the fetch it finds.
 *
 * It answers once the newest check has answered, which is what a caller that reads the answer
 * needs (`unauthorized` in `write-store.ts`). Another ask made while this one's check is out - a
 * second write's 401, news of a sign-in - cancels that check and starts its own. Dispatch's client
 * has this ask's invalidation wait for that newer check (`DispatchQueryClient`), and a client of
 * TanStack's own ends it at the cancel, before any check has answered; either way the wait goes on
 * while a check is out. A check the network paused, offline, has not answered either: TanStack
 * calls it `paused` rather than `fetching`, and only `idle` says no check is out, so the wait goes
 * on until the network returns and the check answers.
 *
 * `read` is what the check is for. The write store asks for a write answered 401, and holds that
 * write's next attempt on the check's answer (`unauthorized` in `write-store.ts`). No write waits
 * for the browser's budget of background starts, so that check is a person's read
 * (`INTERACTIVE_READ`). Every other caller asks for news no one asked for at that moment - a live
 * socket refused or closed, a write refused for its session, another tab's sign-in, the sign-out
 * a gone tab left undecided - and holds nothing on the answer. Its check is a background read,
 * the default (`BACKGROUND_READ`).
 *
 * A background ask made while a person's check is out cancels that check and starts a background
 * one, which waits for the budget. The person's ask then waits on that check. Its invalidation
 * follows the newer check but promotes nothing, so the ask waits on each check out in turn, and on
 * the invalidation only once no check is out. A person's ask promotes each check before it waits
 * on it (`promoteFetchOut`), so that check goes at once as the person's read. A check that is no
 * background read is left as it is.
 */
export async function askSignInAgain(
  client: QueryClient,
  read: ReadRequestContext = BACKGROUND_READ
): Promise<void> {
  const asked = readingAs(client, read, () => {
    void client.cancelQueries({ queryKey: ["whoami"] });
    return client.invalidateQueries({ queryKey: ["whoami"] });
  });
  const whoami = client.getQueryCache().find({ exact: true, queryKey: ["whoami"] });
  if (whoami !== undefined) {
    for (let out = fetchOut(whoami); out !== undefined; out = fetchOut(whoami)) {
      if (read.purpose === "interactive") promoteFetchOut(client, whoami);
      await out.catch(() => undefined);
    }
  }
  await asked;
}

/**
 * Puts `updater`'s value into the query `queryKey` over every read of it still out. A read in
 * flight was asked before this write, so what it answers of what the write is of is the state
 * the write replaces, and its answer would put that state back when it lands: a mark's answer
 * that clears an unread count would be undone by the count a read asked before the mark brings
 * (`storeAgentState`, `unread.ts`). So the read is cancelled first, in the same synchronous step
 * as the write, as `askSignInAgain` and the board's moves (`board-moves.ts`) cancel theirs:
 * TanStack's cancel takes effect at once, and puts back the state from before that read, which
 * the write then replaces. Nothing runs between the two. A refetch `DispatchQueryClient` held
 * behind the cancelled read (`#refetch`) starts only once that read has settled, after this
 * write, so it asks for the state the write is of. An awaited cancel would put the write after
 * that refetch has started, and every reader of this step would still read the value the write
 * replaces. A read it cancels was asked for a reason - news of another change, a view mounting -
 * and its answer would have brought that news beside the old value, so once the write is in the
 * query is read again, if anything still shows it: the read asked then is asked after the write,
 * and answers both. A refetch that waited on the cancelled read - the invalidation that started
 * it - waits on the read asked again instead (`DispatchQueryClient`), so a hold through it
 * (`api/read-bound.ts`) ends on that read's answer and not at the cancel. The state the cancel
 * puts back can be a search timeout. An automatic invalidation skips that query, so repeat the
 * canceled read directly if the query is active. This does not clear the cached fallback notice.
 * With no read out, the query is not read again, and a search held after such an answer stays
 * held: a write by hand leaves its last answer, the timeout, but marks the query fresh for its
 * `staleTime`, so the palette opened again and the words typed, or the same words typed again,
 * would find it fresh and send nothing, and the bar would show the hits with no Retry. So the
 * write marks it stale again (`Query.invalidate`, which starts no fetch): it stays held, and what
 * the reader does asks. A write made before Dispatch has taken it may hold its query's reads first
 * (`holdBackReads`), and then that read waits for the hold to end too. The read asked again reads
 * for the caller (`callerRead`): a person's, as a write's own answer is, unless an automatic
 * caller says otherwise (`readingAs`). Answers what `setQueryData` answers.
 */
export function replaceQueryData<T>(
  client: QueryClient,
  queryKey: QueryKey,
  updater: Updater<T | undefined, T | undefined>
): T | undefined {
  const fetchStatus = client.getQueryState(queryKey)?.fetchStatus ?? "idle";
  void client.cancelQueries({ exact: true, queryKey });
  const written = client.setQueryData<T>(queryKey, updater);
  const query = client.getQueryCache().find({ exact: true, queryKey });
  if (query !== undefined && heldAfterSearchTimeout(query)) {
    if (fetchStatus !== "idle" && query.isActive()) {
      void query
        .fetch(undefined, { meta: readFetchMeta(callerRead(client)) })
        .catch(() => undefined);
    } else {
      query.invalidate();
    }
  } else if (fetchStatus !== "idle") {
    void client.invalidateQueries({ exact: true, queryKey, refetchType: "active" });
  }
  return written;
}

/** What a write holds back (`holdBackReads`): the queries its value stands in, each by its exact
 *  key, and, where other people write those queries too, the live event that says Dispatch has
 *  taken the write. */
export interface ReadHold {
  readonly keys: readonly QueryKey[];
  /** Whether `event`, delivered to `viewer`'s feed, is one the write publishes: Dispatch publishes
   *  it once the write has committed, so a read asked after it answers the write too. */
  readonly endsOn?: (event: DispatchEvent, viewer: string | undefined) => boolean;
  /** How many such events the hold waits for: one, unless it stands for several writes that each
   *  publish their own (a bulk snooze, one for each ask). */
  readonly events?: number;
}

/**
 * What ends a hold's holding of reads (`holdBackReads`): its write calls it once its answer or
 * refusal is in, with how many of the writes the hold stands for (`ReadHold.events`) Dispatch
 * refused with no earlier attempt of the write that may have landed unseen (`refusedByDispatch`),
 * none where it leaves that out. Dispatch commits nothing of such a write, so it publishes no event
 * for it, and the hold waits for none. A write refused after such an attempt - in the same try,
 * with no answer to it, or in an earlier try a lapse stopped - may have landed, and its hold waits
 * for its event as an answered write's does.
 */
export type EndReadHold = (refused?: number) => void;

/** One hold: the hashes of the queries it holds back while `holding`, and the events of its write
 *  it still waits for. */
interface HeldReads {
  readonly hashes: ReadonlySet<string>;
  readonly endsOn: ReadHold["endsOn"];
  /** How many of its write's events have still to come (`ReadHold.events`): none for a hold that
   *  ends on no event. */
  eventsDue: number;
  /** Whether it holds back its queries' reads still: not once its write's answer or refusal is
   *  in, nor past its deadline, though it may wait for its write's events after either. */
  holding: boolean;
  /** Whether its write's answer or refusal is in. */
  answered: boolean;
  /** Ends it whole: it lets the reads it held go, and waits for no event any more. */
  readonly drop: () => void;
}

/** The holds a client's writes keep on its reads (`holdBackReads`), in the order they began, the
 *  reads waiting for one to end, and the queries whose held read was given up while it waited, by
 *  their keys' hashes. */
interface ReadHolds {
  readonly held: Set<HeldReads>;
  readonly waiting: Set<() => void>;
  readonly givenUp: Map<string, QueryKey>;
}

const readHolds = new WeakMap<QueryClient, ReadHolds>();

/** Whether one of `holds` still holds back the query `queryKey`, by its exact key. */
function holdsRead(holds: ReadHolds, queryKey: QueryKey): boolean {
  const hash = hashKey(queryKey);
  for (const hold of holds.held) {
    if (hold.holding && hold.hashes.has(hash)) return true;
  }
  return false;
}

/** Whether a write holds back the reads of `queryKey`, by its exact key (`holdBackReads`): what a
 *  list view's projection asks of a frame, which may then have been composed before that write was
 *  taken (`api/live-list-projection.ts`). */
export function readsHeldBack(client: QueryClient, queryKey: QueryKey): boolean {
  const holds = readHolds.get(client);
  return holds !== undefined && holdsRead(holds, queryKey);
}

/** Lets go the reads `hold` holds back, once: each read waiting that no other hold names asks,
 *  and each query whose held read was given up, and that no hold names now, is read again. */
function letReadsGo(client: QueryClient, holds: ReadHolds, hold: HeldReads): void {
  if (!hold.holding) return;
  hold.holding = false;
  for (const check of [...holds.waiting]) check();
  for (const [hash, queryKey] of holds.givenUp) {
    if (holdsRead(holds, queryKey)) continue;
    holds.givenUp.delete(hash);
    if ((client.getQueryState(queryKey)?.fetchStatus ?? "idle") !== "idle") continue;
    void client.invalidateQueries({ exact: true, queryKey, refetchType: "active" });
  }
}

/** Resolves once no hold names the read's query; rejects if the read is cancelled first, and
 *  notes its query to be read again once no hold names it (`holdBackReads`). */
function holdEnded(
  holds: ReadHolds,
  context: { readonly queryKey: QueryKey; readonly signal: AbortSignal }
): Promise<void> {
  // Read only here: once a fetch reads its signal, query-core cancels it when the last observer
  // unmounts, which a read that is not held has no reason to invite (`projectIssuesQuery`).
  const { signal } = context;
  const ended = Promise.withResolvers<void>();
  const stop = () => {
    holds.waiting.delete(check);
    signal.removeEventListener("abort", abort);
  };
  const abort = () => {
    stop();
    holds.givenUp.set(hashKey(context.queryKey), context.queryKey);
    ended.reject(signal.reason);
  };
  const check = () => {
    if (holdsRead(holds, context.queryKey)) return;
    stop();
    ended.resolve();
  };
  holds.waiting.add(check);
  signal.addEventListener("abort", abort);
  return ended.promise;
}

/**
 * Holds back every read of the queries `hold.keys` name, each by its exact key, that starts from
 * now until the hold ends: what a write keeps while its optimistic value stands in those queries
 * and Dispatch has not taken it. A read that started after the optimistic write and reached
 * Dispatch before the write did would answer the state the write replaces, and put it back over
 * the optimistic value while the write is still out; held, it asks once the hold ends, as
 * `projectIssuesQuery` waits for the board's moves. A read already out when the hold starts is not
 * held: the write cancels it (`replaceQueryData`).
 *
 * A held read keeps back more than the old state: whatever anybody else changed in those queries
 * meanwhile shows only once it asks. So a hold lets its reads go soon, at the first of: the
 * function this answers, which the write calls once its answer or refusal is in; the write's own
 * live event (`hold.endsOn`, heard through `hearLiveEvent`), or as many of them as `hold.events`
 * says, published once Dispatch has committed the write, so a read asked after it answers the
 * write and every change since; and `SEND_DEADLINE_MS` after the hold began, by when its write is
 * late at the latest (a write goes late that long after it is sent, and it is sent at the press or
 * after it), so no read waits longer than that for a write that may not reach Dispatch soon.
 *
 * An event says that one write is in, and no event names a tab, so each event ends one hold at
 * most (`hearLiveEvent`): a second write of the same kind may still be out, and its hold must not
 * end on the first one's event. So a hold whose reads went before its event came still waits for
 * that event, holding no read, and takes it ahead of every hold still holding, so the event ends
 * no later write's hold when it comes. That is so from its answer, and from its deadline while its
 * write is still out: Dispatch can take a write after its deadline, and its event then comes after
 * it too. The event can come seconds after the answer even with the live socket up all along:
 * Dispatch commits the write, then answers it, and its feed carries the event only once the event
 * stream relay's safe horizon has passed it, which trails the longest event write open in
 * Dispatch's database (`events/horizon.go`), whichever client of the database holds it.
 * Nothing bounds that lag, so a hold waits for its event until `SEND_DEADLINE_MS` after its answer:
 * it holds no read meanwhile, so where its event never comes it only takes a later write's, whose
 * hold then ends at its own answer, later and never sooner. A write Dispatch refused with no
 * earlier attempt of the write that may have landed unseen publishes no event, and its hold waits
 * for none (`EndReadHold`). A write never answered - the page tries a snooze for as long as the
 * reader leaves it - waits until `IDEMPOTENCY_KEY_TTL_MS` after the hold began, a day, the
 * longest Dispatch keeps a write's key, so no hold outlives that.
 *
 * The write's answer, put in over the reads still out, cancels a held read too, though it has
 * asked nothing yet, and what it was asked for - news of another change, a view mounting - would
 * go unread: such a query is read again once no hold names it, if anything still shows it and no
 * read of it is out already (the one `replaceQueryData` asks). It is read again as the person's
 * read when their write's answer ends the hold, and as a background read when its deadline or its
 * write's event does, which no one pressed (`readInBackground`). `DispatchQueryClient` holds a read
 * back in its query's function, after `onAttempt` is told, so a plain `QueryClient` lets every read
 * go. The function this answers lets the hold's reads go once; called again, it does nothing.
 */
export function holdBackReads(client: QueryClient, hold: ReadHold): EndReadHold {
  let holds = readHolds.get(client);
  if (holds === undefined) {
    holds = { givenUp: new Map(), held: new Set(), waiting: new Set() };
    readHolds.set(client, holds);
  }
  const ours = holds;
  const held: HeldReads = {
    answered: false,
    drop: () => {
      ours.held.delete(held);
      clearTimeout(ends);
      letReadsGo(client, ours, held);
    },
    endsOn: hold.endsOn,
    eventsDue: hold.endsOn === undefined ? 0 : (hold.events ?? 1),
    hashes: new Set(hold.keys.map((key) => hashKey(key))),
    holding: true,
  };
  ours.held.add(held);
  // What ends it short of its events: its deadline, then for a write still out the key's lifetime,
  // and once the answer is in, `SEND_DEADLINE_MS` after it.
  let ends = setTimeout(() => {
    readInBackground(client, () => {
      if (held.eventsDue === 0) held.drop();
      else letReadsGo(client, ours, held);
    });
    if (held.eventsDue === 0) return;
    ends = setTimeout(held.drop, IDEMPOTENCY_KEY_TTL_MS - SEND_DEADLINE_MS);
  }, SEND_DEADLINE_MS);
  return (refused = 0) => {
    if (held.answered) return;
    held.answered = true;
    held.eventsDue = Math.max(0, held.eventsDue - refused);
    if (held.eventsDue === 0 || !ours.held.has(held)) {
      held.drop();
      return;
    }
    letReadsGo(client, ours, held);
    clearTimeout(ends);
    ends = setTimeout(held.drop, SEND_DEADLINE_MS);
  };
}

/**
 * Gives `event` to one hold that waits for an event it matches (`ReadHold.endsOn`), and to no
 * other; the event ends that hold once it has had as many as it waits for. The live feed's every
 * event comes here (`useEventFeed`), before the refresh it asks for, which then reads past the hold
 * it ended. `viewer` is the login signed in.
 *
 * One event is one write's, and no event names a tab. The hold that takes it is the oldest whose
 * write's answer is in, since that write is in and its event is due, or else the oldest whose
 * write is still out, which is a hold past its deadline before any hold still holding: a hold
 * waits for its write's events after it lets its reads go (`holdBackReads`), so a write's event,
 * though it comes after the write's answer or deadline, finds its own write's hold and not a later
 * one's. Where the event names the entity written, a hold matches that entity's events alone, and
 * of two writes of one entity - two components saves of an issue, which go out in press order on
 * the issue's line - the older one's event comes first. Where it names none (a snooze's names no
 * ask, a Mark all read's no thread), a hold may take another write's event in place of its own,
 * and that write's hold then takes the first one's event when it comes.
 *
 * A hold that holds reads ends early, on another write's event, in three cases. Dispatch takes two
 * writes still out in the other order than their presses, which no event can tell apart. A write's
 * event comes after its hold stopped waiting for it: more than `SEND_DEADLINE_MS` after its answer
 * (the safe horizon of Dispatch's event stream held it back that long, or the live socket was down
 * that long), or a day after its press for a write never answered. And a Mark all read or a
 * dismiss that moves threads of several projects publishes one event for each, so its later ones
 * count toward the next such hold still out. In each, the read the hold let go can show the state
 * from before that write's press until the write's answer comes. Every other misreading ends a
 * hold later, never sooner: a write Dispatch took that publishes no such event (it moved nothing)
 * may take a later write's, and so may a write still out past its deadline - a snooze Dispatch has
 * not answered takes the next snooze event - and a write Dispatch refused after an earlier attempt
 * of the write that may have landed unseen, in the same try or an earlier one, which waits for its
 * event though no attempt of it may have landed; the hold whose event it was then ends at its own
 * answer, later and never sooner.
 */
export function hearLiveEvent(
  client: QueryClient,
  event: DispatchEvent,
  viewer: string | undefined
): void {
  const holds = readHolds.get(client);
  if (holds === undefined) return;
  let taker: HeldReads | undefined;
  for (const hold of holds.held) {
    if (hold.eventsDue === 0 || hold.endsOn?.(event, viewer) !== true) continue;
    if (hold.answered) {
      taker = hold;
      break;
    }
    taker ??= hold;
  }
  if (taker === undefined) return;
  taker.eventsDue -= 1;
  if (taker.eventsDue === 0) readInBackground(client, taker.drop);
}
