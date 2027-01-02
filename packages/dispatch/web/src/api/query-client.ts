import type { AuthenticatedUser, DispatchEvent } from "@legion/contracts";
import {
  IDEMPOTENCY_KEY_TTL_MS,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
} from "@legion/contracts/dispatch-api-constants";
import {
  CancelledError,
  type DefaultError,
  type DefaultedQueryObserverOptions,
  hashKey,
  notifyManager,
  type Query,
  type QueryCache,
  type QueryCacheNotifyEvent,
  QueryClient,
  type QueryClientConfig,
  type QueryFunction,
  type QueryKey,
  type QueryObserverOptions,
  type QueryState,
  type RefetchOptions,
  type RefetchQueryFilters,
  timeoutManager,
  type Updater,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { keepAskRefusals } from "./ask-refusals";
import {
  ApiError,
  isEventHeadUnavailable,
  isMissingOrForbidden,
  isNotOfferedYet,
  isReadRefusal,
  isRetryableQueryError,
  isSearchTimeout,
} from "./client";
import { firstAttemptFunction } from "./first-attempt-function";
import { inboxReadsBeside, isInboxNumber, otherReadsOf } from "./other-reads";
import { owedIndexWait } from "./owed-index";
import {
  backgroundRead,
  promote,
  type ReadContext,
  readContext,
  readingAs,
  sharedRead,
} from "./read-purpose";

export const QUERY_RETRY_DELAY_MS = 500;

timeoutManager.setTimeoutProvider<number>({
  clearInterval: (id) => window.clearInterval(id),
  clearTimeout: (id) => window.clearTimeout(id),
  setInterval: (poll, delay) =>
    window.setInterval(() => readingAs(backgroundRead(), () => poll()), delay),
  setTimeout: (run, delay) => window.setTimeout(run, delay),
});

const RETRY_AFTER_CEILING_MS = 30_000;

export const EVENT_HEAD_RETRY_CEILING_MS = 5_000;

export function queryRetry(failureCount: number, error: unknown): boolean {
  return isEventHeadUnavailable(error) || (failureCount < 2 && isRetryableQueryError(error));
}

export function pageRetry(failureCount: number, error: unknown): boolean {
  return !isNotOfferedYet(error) && queryRetry(failureCount, error);
}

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

export const APP_QUERY_DEFAULTS = {
  retry: queryRetry,
  retryDelay: queryRetryDelay,
  refetchInterval: owedIndexWait,
  refetchOnWindowFocus: true,
  staleTime: 30_000,
} as const;

function fetchOut(query: Query): Promise<unknown> | undefined {
  return query.state.fetchStatus === "idle" ? undefined : query.promise;
}

export function readOut(client: QueryClient, queryKey: QueryKey): Promise<unknown> | undefined {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  return query === undefined ? undefined : fetchOut(query);
}

function answersAFetch(event: QueryCacheNotifyEvent): boolean {
  if (event.type === "removed") return true;
  if (event.type !== "updated") return false;
  const { action } = event;
  return action.type === "error" || (action.type === "success" && action.manual !== true);
}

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
      (isMeaningTimeoutResult(query.state.data) || isCountTimeoutResult(query.state.data)))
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

function isCountTimeoutResult(data: unknown): boolean {
  return (
    data !== null &&
    typeof data === "object" &&
    "total_capped" in data &&
    data.total_capped === true &&
    "total" in data &&
    "reachable" in data &&
    data.total === data.reachable
  );
}

function unlessHeldAfterSearchTimeout<Q extends Parameters<typeof heldAfterSearchTimeout>[0], V>(
  option: V | ((query: Q) => V)
): (query: Q) => V | false {
  return (query) => {
    if (heldAfterSearchTimeout(query)) return false;
    return typeof option === "function" ? (option as (query: Q) => V)(query) : option;
  };
}

function isAskListKey(key: QueryKey): boolean {
  return key[0] === "asks" || (key.length === 3 && key[0] === "artifact" && key[2] === "asks");
}

interface AskListReadStart {
  readonly startedAt: number;
  readonly startedOrder: number;
}

interface AskListReadTime extends AskListReadStart {
  readonly landedAt: number;
  readonly landedOrder: number;
}

interface FollowUp {
  context: ReadContext;
  readonly ended: Promise<boolean>;
}

const readContexts = new WeakMap<Query, ReadContext>();
const unanswered = new WeakSet<Query>();

function promoteWhenAPersonJoins(query: Query): void {
  const fetch = query.fetch.bind(query);
  query.fetch = (options, fetchOptions) => {
    if (query.state.fetchStatus !== "idle" && readContext(false).purpose !== "background") {
      promote(readContexts.get(query));
    }
    return fetch(options, fetchOptions);
  };
}

function noteReadContext(event: QueryCacheNotifyEvent): void {
  if (event.type === "added") promoteWhenAPersonJoins(event.query);
  if (event.type !== "updated") return;
  const { action, query } = event;
  if (action.type === "fetch") {
    const context = readContext(query.state.data === undefined);
    if (context.purpose !== "background" || !owesAPersonsRead(query)) {
      readContexts.set(query, context);
    }
    unanswered.add(query);
    return;
  }
  const cancels = action.type === "setState" && query.state.fetchStatus === "idle";
  if (cancels || answersAFetch(event)) unanswered.delete(query);
}

export function keepingUnanswered(query: Query | undefined, replace: () => void): void {
  const waits = query !== undefined && unanswered.has(query);
  replace();
  if (waits) unanswered.add(query);
}

export function lastReadContext(query: Query): ReadContext | undefined {
  return readContexts.get(query);
}

export function owesAPersonsRead(query: Query): boolean {
  const last = readContexts.get(query);
  return last !== undefined && last.purpose !== "background" && unanswered.has(query);
}

export class DispatchQueryClient extends QueryClient {
  readonly #attempts = new Set<(queryHash: string) => void>();
  readonly #followUps = new Map<string, FollowUp>();
  readonly #told = new WeakSet<object>();
  #askEventOrder = 0;
  readonly #askReads = new WeakMap<Query, AskListReadStart>();
  readonly #askDataReads = new WeakMap<Query, AskListReadTime>();
  readonly #askAnswerOrders = new WeakMap<Query, ReadonlyMap<string, number>>();

  constructor(config?: QueryClientConfig) {
    super(config);
    keepAskRefusals(this);
    const cache = this.getQueryCache();
    const onFocus = cache.onFocus.bind(cache);
    const onOnline = cache.onOnline.bind(cache);
    cache.onFocus = () => readingAs(backgroundRead(), onFocus);
    cache.onOnline = () => readingAs(backgroundRead(), onOnline);
    cache.subscribe((event) => noteRead(cache, event));
    cache.subscribe((event) => {
      noteReadContext(event);
      if (event.type !== "updated" || event.action.type !== "success") return;
      if (!isAskListKey(event.query.queryKey)) return;
      if (event.action.manual === true) return;
      const started = this.#askReads.get(event.query);
      if (started === undefined) {
        this.#askDataReads.delete(event.query);
        return;
      }
      this.#askDataReads.set(event.query, {
        ...started,
        landedAt: event.query.state.dataUpdatedAt,
        landedOrder: ++this.#askEventOrder,
      });
      const answers = this.#askAnswerOrders.get(event.query);
      if (answers !== undefined) {
        const stillStale = new Map(
          [...answers].filter(([, order]) => order > started.startedOrder)
        );
        if (stillStale.size === 0) this.#askAnswerOrders.delete(event.query);
        else this.#askAnswerOrders.set(event.query, stillStale);
      }
    });
  }

  askListReadTime(queryKey: QueryKey): AskListReadTime | undefined {
    const query = this.getQueryCache().find({ exact: true, queryKey });
    return query === undefined ? undefined : this.#askDataReads.get(query);
  }

  askListAnswers(queryKey: QueryKey): ReadonlyMap<string, number> | undefined {
    const query = this.getQueryCache().find({ exact: true, queryKey });
    return query === undefined ? undefined : this.#askAnswerOrders.get(query);
  }

  recordAskAnswer(queryKey: QueryKey, askId: string): void {
    const order = ++this.#askEventOrder;
    for (const query of this.getQueryCache().findAll({
      queryKey,
      predicate: (candidate) => isAskListKey(candidate.queryKey),
    })) {
      const answers = new Map(this.#askAnswerOrders.get(query));
      answers.set(askId, order);
      this.#askAnswerOrders.set(query, answers);
    }
  }

  readonly onAttempt = (listener: (queryHash: string) => void): (() => void) => {
    this.#attempts.add(listener);
    return () => this.#attempts.delete(listener);
  };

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
    if (defaulted !== options) {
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
      const query = this.getQueryCache().get(queryHash);
      const run = firstAttemptFunction(query, queryFn);
      const reading = (query === undefined ? undefined : lastReadContext(query)) ?? readContext();
      const send = () => {
        if (query !== undefined && isAskListKey(query.queryKey)) {
          this.#askReads.set(query, { startedAt: Date.now(), startedOrder: ++this.#askEventOrder });
        }
        return readingAs(reading, () => run(context));
      };
      const holds = readHolds.get(this);
      if (holds === undefined || !holdsRead(holds, context.queryKey)) return send();
      return holdEnded(holds, context).then(send);
    };
    this.#told.add(telling);
    if (defaulted === options) return { ...defaulted, queryFn: telling };
    defaulted.queryFn = telling;
    return defaulted;
  }

  override refetchQueries<TTaggedQueryKey extends QueryKey = QueryKey>(
    filters?: RefetchQueryFilters<TTaggedQueryKey>,
    options: RefetchOptions = {}
  ): Promise<void> {
    const bounded = waitingForPaused.has(this);
    const promises = notifyManager.batch(() =>
      this.getQueryCache()
        .findAll(filters)
        .filter(
          (query) => !query.isDisabled() && !query.isStatic() && !heldAfterSearchTimeout(query)
        )
        .map((query) => {
          const ended = this.#refetch(query, options);
          this.#note(query, this.#followUps.get(query.queryHash)?.ended ?? ended);
          return bounded
            ? ended.then((cancelled) => (cancelled ? this.#answerAfter(query) : undefined))
            : ended;
        })
    );
    return Promise.all(promises).then(() => undefined);
  }

  #note(query: Query, own: Promise<boolean>): void {
    notes.get(this)?.push(
      own.then(
        async (cancelled) => {
          await (cancelled ? nextAnswer(this, query) : untilAnswered(this, query.queryHash));
        },
        () => undefined
      )
    );
  }

  #refetch(query: Query, options: RefetchOptions): Promise<boolean> {
    const running = fetchOut(query);
    if (running === undefined) {
      const fetched = query.fetch(undefined, { ...options, cancelRefetch: false });
      const rethrow = options.throwOnError === true;
      const answered = this.#answered(query, query.promise ?? fetched, fetched, rethrow);
      return rethrow ? answered : answered.catch(() => false);
    }
    const hash = query.queryHash;
    const context = readContext(false);
    if (context.purpose !== "background") promote(readContexts.get(query));
    let followUp = this.#followUps.get(hash);
    if (followUp === undefined) {
      const ended = running
        .then(
          () => undefined,
          () => undefined
        )
        .then(() => {
          const asked = this.#followUps.get(hash)?.context ?? context;
          this.#followUps.delete(hash);
          if (
            this.getQueryCache().get(hash) !== query ||
            query.isDisabled() ||
            query.isStatic() ||
            heldAfterSearchTimeout(query)
          ) {
            return false;
          }
          const newer = fetchOut(query);
          if (newer !== undefined) {
            return this.#answered(query, newer, newer, false).catch(() => false);
          }
          return readingAs(asked, () => this.#refetch(query, options));
        });
      followUp = { context, ended };
      this.#followUps.set(hash, followUp);
    } else {
      followUp.context = sharedRead([followUp.context, context]);
    }
    return query.state.fetchStatus === "paused" && !waitingForPaused.has(this)
      ? Promise.resolve(false)
      : followUp.ended;
  }

  #answered(
    query: Query,
    request: Promise<unknown>,
    fetched: Promise<unknown>,
    rethrow: boolean
  ): Promise<boolean> {
    return request.then(
      () => fetched.then(() => false),
      (error: unknown) => {
        if (!(error instanceof CancelledError)) return fetched.then(() => false);
        const newer = fetchOut(query);
        if (newer !== undefined && newer !== request) {
          void fetched.catch(() => undefined);
          return this.#answered(query, newer, newer, rethrow);
        }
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

export interface FailedRead {
  readonly refused: boolean;
  readonly error: unknown;
  readonly nextPage: boolean;
}

const refusedAttempts = new WeakMap<Query, unknown>();
const failedReads = new WeakMap<Query, FailedRead>();
const refusedItself = new WeakSet<Query>();
const actedSinceRead = new WeakMap<Query, Promise<unknown> | undefined>();

export function endsRead(event: QueryCacheNotifyEvent): boolean {
  if (event.type !== "updated") return false;
  const { action } = event;
  if (action.type === "success") return action.manual !== true;
  return action.type === "error" && !(action.error instanceof CancelledError);
}

function noteRead(cache: QueryCache, event: QueryCacheNotifyEvent): void {
  if (event.type !== "updated") return;
  const { action, query } = event;
  if (action.type === "fetch") {
    refusedAttempts.delete(query);
    return;
  }
  if (action.type === "setState") {
    const emptied = query.state.status === "pending";
    if (emptied && failedReads.get(query)?.refused !== true) failedReads.delete(query);
    return;
  }
  const ended = endsRead(event);
  if (action.type === "success") {
    if (
      ended &&
      (query.state.fetchMeta?.fetchMore === undefined || failedReads.get(query)?.nextPage === true)
    ) {
      failedReads.delete(query);
      refusedItself.delete(query);
      if (actedSinceRead.get(query) !== query.promise) actedSinceRead.delete(query);
      for (const read of inboxReadsBeside(cache, query)) {
        if (isInboxNumber(read)) refusedItself.delete(read);
        if (failedReads.get(read)?.refused === true && !refusedItself.has(read)) {
          failedReads.delete(read);
        }
      }
    }
    return;
  }
  if (!ended && action.type !== "failed") return;
  const { error } = action as { readonly error: unknown };
  if (
    isReadRefusal(error) &&
    (!refusedAttempts.has(query) || isNotOfferedYet(refusedAttempts.get(query)))
  ) {
    refusedAttempts.set(query, error);
  }
  if (!ended) return;
  const nextPage = query.state.fetchMeta?.fetchMore !== undefined;
  if (!refusedAttempts.has(query)) {
    noteFailure(query, { error, nextPage, refused: false });
    return;
  }
  refusedItself.add(query);
  const failed = { error: refusedAttempts.get(query), nextPage, refused: true };
  for (const read of [query, ...otherReadsOf(cache, query)]) noteFailure(read, failed);
}

function noteFailure(query: Query, failed: FailedRead): void {
  const standing = failedReads.get(query);
  const nextPage = failed.nextPage && standing?.nextPage !== false;
  if (standing?.refused === true && !(failed.refused && isNotOfferedYet(standing.error))) {
    if (standing.nextPage && !nextPage) failedReads.set(query, { ...standing, nextPage });
    return;
  }
  if (standing?.nextPage === false && failed.nextPage && !failed.refused) return;
  failedReads.set(query, { ...failed, nextPage });
}

export function failureOf(query: Query | undefined): FailedRead | undefined {
  if (query === undefined) return undefined;
  const { error, status } = query.state;
  const noted = failedReads.get(query);
  if (noted !== undefined || status !== "error") return noted;
  return {
    error,
    nextPage: query.state.fetchMeta?.fetchMore !== undefined,
    refused: isReadRefusal(error),
  };
}

export function failedRead(client: QueryClient, queryKey: QueryKey): FailedRead | undefined {
  const query = client.getQueryCache().get(hashKey(queryKey));
  return failureOf(query);
}

interface PageFailedRead {
  readonly error: Error;
  readonly gone: boolean;
  readonly nextPage: boolean;
}

const pageFailedReads = new WeakMap<Query, PageFailedRead>();

function pageFailedRead(query: Query): PageFailedRead | undefined {
  const failed = failedReads.get(query);
  if (failed === undefined) return undefined;
  const { nextPage, refused } = failed;
  const error = (query.state.error ?? failed.error) as Error;
  const gone = refused && isMissingOrForbidden(failed.error);
  const drawn = pageFailedReads.get(query);
  if (drawn?.error === error && drawn.gone === gone && drawn.nextPage === nextPage) return drawn;
  const read = { error, gone, nextPage };
  pageFailedReads.set(query, read);
  return read;
}

export function useFailedRead(queryKey: QueryKey): PageFailedRead | undefined {
  const client = useQueryClient();
  const queryHash = hashKey(queryKey);
  const subscribe = useCallback(
    (onChange: () => void) =>
      client.getQueryCache().subscribe((event) => {
        if (event.query.queryHash === queryHash && event.type === "updated") onChange();
      }),
    [client, queryHash]
  );
  return useSyncExternalStore(subscribe, () => {
    const query = client.getQueryCache().get(queryHash);
    return query === undefined ? undefined : pageFailedRead(query);
  });
}

export function noteAct(client: QueryClient, queryKey: QueryKey): void {
  const query = client.getQueryCache().get(hashKey(queryKey));
  if (query !== undefined) actedSinceRead.set(query, fetchOut(query));
}

export function actNotReadBack(client: QueryClient, queryKey: QueryKey): boolean {
  const query = client.getQueryCache().get(hashKey(queryKey));
  return query !== undefined && actedSinceRead.has(query) && failureOf(query) !== undefined;
}

const waitingForPaused = new WeakSet<QueryClient>();

export function waitingForPausedReads<T>(client: QueryClient, read: () => T): T {
  waitingForPaused.add(client);
  try {
    return read();
  } finally {
    waitingForPaused.delete(client);
  }
}

const notes = new WeakMap<QueryClient, Promise<void>[]>();

export function notingReads<T>(client: QueryClient, reads: Promise<void>[], read: () => T): T {
  const outer = notes.get(client);
  notes.set(client, reads);
  try {
    return read();
  } finally {
    if (outer === undefined) notes.delete(client);
    else notes.set(client, outer);
  }
}

function nextAnswer(client: QueryClient, query: Query): Promise<boolean> {
  const cache = client.getQueryCache();
  const drawn = () => cache.get(query.queryHash) === query && query.isActive();
  if (!drawn()) return Promise.resolve(false);
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const stop = cache.subscribe((event) => {
    if (event.query !== query) return;
    const answered = endsRead(event) && failureOf(query)?.refused !== false;
    if (!answered && drawn()) return;
    stop();
    resolve(answered && failureOf(query) === undefined);
  });
  return promise;
}

export async function untilAnswered(client: QueryClient, queryHash: string): Promise<void> {
  const query = client.getQueryCache().get(queryHash);
  if (query !== undefined && failureOf(query)?.refused === false) await nextAnswer(client, query);
}

/**
 * Reads a drawn query again and resolves at the answer of a read that started after this call: true
 * when it brought data, false when Dispatch refused it or nothing draws the query any more.
 */
export async function readAfresh(client: QueryClient, queryKey: QueryKey): Promise<boolean> {
  const query = client.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined) return false;
  promote(readContexts.get(query));
  await fetchOut(query)?.then(
    () => undefined,
    () => undefined
  );
  const answer = nextAnswer(client, query);
  void client.invalidateQueries({ exact: true, queryKey });
  return answer;
}

export function invalidateWaitingForPaused(client: QueryClient, queryKey: QueryKey): Promise<void> {
  return waitingForPausedReads(client, () => client.invalidateQueries({ queryKey }));
}

const signInNews = new WeakMap<QueryClient, number>();

export function signInToldAt(client: QueryClient): number {
  return signInNews.get(client) ?? 0;
}

export function askAfterSignInNews(client: QueryClient): Promise<void> {
  signInNews.set(client, Date.now());
  return askSignInAgain(client);
}

export function signedInLogin(client: QueryClient): string | undefined {
  return client.getQueryData<AuthenticatedUser>(["whoami"])?.login;
}

export async function askSignInAgain(client: QueryClient): Promise<void> {
  const asked = client.getQueryCache().find({ exact: true, queryKey: ["whoami"] });
  keepingUnanswered(asked, () => void client.cancelQueries({ queryKey: ["whoami"] }));
  await client.invalidateQueries({ queryKey: ["whoami"] });
  const whoami = client.getQueryCache().find({ exact: true, queryKey: ["whoami"] });
  for (;;) {
    const out = whoami === undefined ? undefined : fetchOut(whoami);
    if (out === undefined) return;
    await out.catch(() => undefined);
  }
}

const readerReadRemovers = new Set<(client: QueryClient) => void>();

/** Adds a step removeReaderReads takes after it removes the reader's queries, for read state a module keeps beside the query cache. */
export function onRemoveReaderReads(remove: (client: QueryClient) => void): void {
  readerReadRemovers.add(remove);
}

export function removeReaderReads(client: QueryClient): void {
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
  for (const remove of readerReadRemovers) remove(client);
}

export function replaceQueryData<T>(
  client: QueryClient,
  queryKey: QueryKey,
  updater: Updater<T | undefined, T | undefined>
): T | undefined {
  const replaced = client.getQueryCache().find({ exact: true, queryKey });
  const fetchStatus = replaced?.state.fetchStatus ?? "idle";
  keepingUnanswered(replaced, () => void client.cancelQueries({ exact: true, queryKey }));
  const written = client.setQueryData<T>(queryKey, updater);
  const query = client.getQueryCache().find({ exact: true, queryKey });
  if (query !== undefined && heldAfterSearchTimeout(query)) {
    if (fetchStatus !== "idle" && query.isActive()) {
      void query.fetch().catch(() => undefined);
    } else {
      query.invalidate();
    }
  } else if (fetchStatus !== "idle") {
    void client.invalidateQueries({ exact: true, queryKey, refetchType: "active" });
  }
  return written;
}

export interface ReadHold {
  readonly keys: readonly QueryKey[];
  readonly endsOn?: (event: DispatchEvent, viewer: string | undefined) => boolean;
  readonly events?: number;
}

export type EndReadHold = (refused?: number) => void;

interface HeldReads {
  readonly hashes: ReadonlySet<string>;
  readonly endsOn: ReadHold["endsOn"];
  eventsDue: number;
  holding: boolean;
  answered: boolean;
  readonly drop: () => void;
}

interface ReadHolds {
  readonly held: Set<HeldReads>;
  readonly waiting: Set<() => void>;
  readonly givenUp: Map<string, QueryKey>;
}

const readHolds = new WeakMap<QueryClient, ReadHolds>();

function holdsRead(holds: ReadHolds, queryKey: QueryKey): boolean {
  const hash = hashKey(queryKey);
  for (const hold of holds.held) {
    if (hold.holding && hold.hashes.has(hash)) return true;
  }
  return false;
}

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

function holdEnded(
  holds: ReadHolds,
  context: { readonly queryKey: QueryKey; readonly signal: AbortSignal }
): Promise<void> {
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
  let ends = setTimeout(() => {
    if (held.eventsDue === 0) {
      held.drop();
      return;
    }
    letReadsGo(client, ours, held);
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
  if (taker.eventsDue === 0) taker.drop();
}
