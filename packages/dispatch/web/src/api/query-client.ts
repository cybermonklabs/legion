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
  type Updater,
} from "@tanstack/react-query";

import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import {
  ApiError,
  isEventHeadUnavailable,
  isNotOfferedYet,
  isReadRefusal,
  isRetryableQueryError,
  isSearchTimeout,
} from "./client";
import { firstAttemptFunction } from "./first-attempt-function";
import {
  equivalentItemReads,
  inboxReadsBeside,
  isInboxNumber,
  isInboxRead,
  issueThreadListMembership,
  membersReadFamily,
  otherReadsOf,
  projectVisibilityOf,
} from "./other-reads";
import type { Artifact, DispatchEvent } from "./types";

export const QUERY_RETRY_DELAY_MS = 500;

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

export class DispatchQueryClient extends QueryClient {
  readonly #attempts = new Set<(queryHash: string) => void>();
  readonly #followUps = new Map<string, Promise<boolean>>();
  readonly #told = new WeakSet<object>();
  readonly #readFailures = new ReadFailures();
  #askEventOrder = 0;
  readonly #askReads = new WeakMap<Query, AskListReadStart>();
  readonly #askDataReads = new WeakMap<Query, AskListReadTime>();
  readonly #askAnswerOrders = new WeakMap<Query, ReadonlyMap<string, number>>();

  constructor(config?: QueryClientConfig) {
    super(config);
    const cache = this.getQueryCache();
    readFailures.set(this, this.#readFailures);
    cache.subscribe((event) => this.#readFailures.noteRead(cache, event));
    cache.subscribe((event) => {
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

  override clear(): void {
    this.#readFailures.clear();
    super.clear();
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
      const send = () => {
        if (query !== undefined) {
          this.#readFailures.begin(query);
          if (isAskListKey(query.queryKey)) {
            this.#askReads.set(query, {
              startedAt: Date.now(),
              startedOrder: ++this.#askEventOrder,
            });
          }
        }
        return run(context);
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
          this.#note(query, this.#followUps.get(query.queryHash) ?? ended);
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
        (cancelled) => (cancelled ? nextAnswer(this, query) : untilAnswered(this, query.queryHash)),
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
    let followUp = this.#followUps.get(hash);
    if (followUp === undefined) {
      followUp = running
        .then(
          () => undefined,
          () => undefined
        )
        .then(() => {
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
          return this.#refetch(query, options);
        });
      this.#followUps.set(hash, followUp);
    }
    return query.state.fetchStatus === "paused" && !waitingForPaused.has(this)
      ? Promise.resolve(false)
      : followUp;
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
  readonly refusalOrder?: number;
}

interface ReadAttempt {
  readonly at: number;
  readonly order: number;
}

export interface ReadAccessChange {
  readonly at: number;
  readonly keys: readonly QueryKey[];
  readonly refused: boolean;
}

type ReadAccessListener = (change: ReadAccessChange) => void;

interface ManualReadAttempt {
  readonly accept: () => boolean;
  readonly refuse: (error: unknown) => void;
}

type RefusedIssueDocument = {
  readonly id: string;
  readonly issueKey: string;
  readonly name: string;
};

type RefusedRead = FailedRead & {
  readonly at: number;
  readonly issueDocument?: RefusedIssueDocument | undefined;
  readonly key: QueryKey;
  readonly refusalOrder: number;
};

const readFailures = new WeakMap<QueryClient, ReadFailures>();
const membersReadHash = hashKey(membersReadFamily);

export function endsRead(event: QueryCacheNotifyEvent): boolean {
  if (event.type !== "updated") return false;
  const { action } = event;
  if (action.type === "success") return action.manual !== true;
  return action.type === "error" && !(action.error instanceof CancelledError);
}

class ReadFailures {
  readonly #started = new WeakMap<Query, ReadAttempt>();
  readonly #answers = new WeakMap<Query, ReadAttempt & { readonly data: unknown }>();
  readonly #listeners = new Set<ReadAccessListener>();
  readonly #failed = new WeakMap<Query, FailedRead>();
  readonly #refused = new Map<string, RefusedRead>();
  readonly #inboxRefusedItself = new Set<string>();
  readonly #threadListRefusalOrders = new Map<string, Map<string, number>>();
  readonly #manualRefusals = new Map<string, number>();
  readonly #manualListeners = new Set<() => void>();
  readonly #answeredMembers = new WeakMap<Query, number>();
  #order = 0;
  #login = 0;
  revision = 0;

  refusedArtifactIdsWithoutAddress(): string[] {
    const byId: [string, number][] = [];
    const addressed = new Set<number>();
    for (const { error, key, refusalOrder } of this.#refused.values()) {
      if (isNotOfferedYet(error)) continue;
      const [kind, id] = key;
      if (kind === "artifact" && key.length === 2 && typeof id === "string") {
        byId.push([id, refusalOrder]);
      } else if (kind === "artifact-ref" || kind === "artifacts" || kind === "doc-summary") {
        addressed.add(refusalOrder);
      }
    }
    return byId.filter(([, order]) => !addressed.has(order)).map(([id]) => id);
  }

  refusedIssueDocuments(issueKey: string): ReadonlyMap<string, string> {
    const documents = new Map<string, string>();
    for (const { error, issueDocument } of this.#refused.values()) {
      if (issueDocument?.issueKey === issueKey && !isNotOfferedYet(error)) {
        documents.set(issueDocument.id, issueDocument.name);
      }
    }
    return documents;
  }

  begin(query: Query): void {
    if (!this.#started.has(query)) {
      this.#started.set(query, {
        at: performance.timeOrigin + performance.now(),
        order: ++this.#order,
      });
    }
  }

  deferStart(query: Query): () => void {
    this.#started.delete(query);
    const request = query.promise;
    return () => {
      if (query.promise === request && query.state.fetchStatus !== "idle") this.begin(query);
    };
  }

  beginManual(key: QueryKey): ManualReadAttempt {
    const hash = hashKey(key);
    const order = ++this.#order;
    const login = this.#login;
    return {
      accept: () => {
        if (login !== this.#login || order < (this.#manualRefusals.get(hash) ?? 0)) {
          return false;
        }
        if (this.#refused.delete(hash)) this.#manualChanged();
        return true;
      },
      refuse: (error) => {
        if (login !== this.#login || !isReadRefusal(error) || isNotOfferedYet(error)) return;
        const refusalOrder = ++this.#order;
        this.#manualRefusals.set(hash, refusalOrder);
        const previous = this.#refused.get(hash);
        const at = performance.timeOrigin + performance.now();
        this.#refused.set(hash, {
          at,
          error: previous?.error ?? error,
          key,
          nextPage: false,
          refusalOrder,
          refused: true,
        });
        this.#manualChanged();
        this.#publish({ at, keys: [key], refused: true });
      },
    };
  }

  subscribeManual(receive: () => void): () => void {
    this.#manualListeners.add(receive);
    return () => this.#manualListeners.delete(receive);
  }

  #manualChanged(): void {
    ++this.revision;
    for (const receive of this.#manualListeners) receive();
  }

  #publish(change: ReadAccessChange): void {
    for (const listener of this.#listeners) {
      try {
        listener(change);
      } catch (error) {
        queueMicrotask(() => {
          throw error;
        });
      }
    }
  }

  subscribe(cache: QueryCache, receive: ReadAccessListener): () => void {
    for (const { at, error, key } of this.#refused.values()) {
      if (!isNotOfferedYet(error)) receive({ at, keys: [key], refused: true });
    }
    for (const query of cache.getAll()) {
      const answer = this.answer(query);
      if (answer !== undefined) {
        receive({
          at: answer.at,
          keys: [...this.#answerKeys(cache, query, false).values()],
          refused: false,
        });
      }
    }
    this.#listeners.add(receive);
    return () => this.#listeners.delete(receive);
  }

  answer(query: Query): ReadAttempt | undefined {
    const answer = this.#answers.get(query);
    return answer?.data === query.state.data ? answer : undefined;
  }

  threadListRefusalOrder(issue: string, id: string): number {
    return this.#threadListRefusalOrders.get(issue)?.get(id) ?? 0;
  }

  clear(): void {
    ++this.#login;
    this.#manualRefusals.clear();
    this.#inboxRefusedItself.clear();
    const changed = this.#refused.size > 0 || this.#threadListRefusalOrders.size > 0;
    this.#refused.clear();
    this.#threadListRefusalOrders.clear();
    if (changed) this.#manualChanged();
  }

  failure(queryKey: QueryKey, query: Query | undefined): FailedRead | undefined {
    return (
      this.#refusal(queryKey, query) ?? (query === undefined ? undefined : this.#failed.get(query))
    );
  }

  #refusal(queryKey: QueryKey, query: Query | undefined): RefusedRead | undefined {
    const direct = this.#refused.get(hashKey(queryKey));
    if (direct !== undefined || queryKey[0] !== membersReadFamily[0]) return direct;
    const family = this.#refused.get(membersReadHash);
    const answered = query === undefined ? undefined : this.#answeredMembers.get(query);
    return (family?.refusalOrder ?? 0) > (answered ?? 0) ? family : undefined;
  }

  noteRead(cache: QueryCache, event: QueryCacheNotifyEvent): void {
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type === "fetch") {
      this.#started.delete(query);
      return;
    }
    const ended = endsRead(event);
    if (!ended && action.type !== "failed") return;
    const started = this.#started.get(query);
    this.#started.delete(query);
    const nextPage = query.state.fetchMeta?.fetchMore !== undefined;
    if (action.type === "success") {
      if (!nextPage || this.#failed.get(query)?.nextPage === true) this.#failed.delete(query);
      if (started !== undefined) this.#noteAnswer(cache, query, started, nextPage);
      return;
    }
    if (action.type !== "failed" && action.type !== "error") return;
    const { error } = action;
    if (isReadRefusal(error)) {
      this.#noteRefusal(cache, query, error, nextPage);
      if (ended) this.#failed.delete(query);
    } else if (ended) {
      const previous = this.#failed.get(query);
      if (!nextPage || previous?.nextPage !== false) {
        this.#failed.set(query, { error, nextPage, refused: false });
      }
      const refusal = this.#refusal(query.queryKey, query);
      if (!nextPage && refusal?.nextPage === true) {
        this.#refused.set(query.queryHash, { ...refusal, nextPage: false });
      }
    }
  }

  #issueDocument(
    cache: QueryCache,
    keys: ReadonlyMap<string, QueryKey>,
    id: string
  ): RefusedIssueDocument | undefined {
    for (const [hash, [kind, issueKey, slug]] of keys) {
      if (kind !== "artifact" && (kind !== "artifacts" || typeof slug !== "string")) continue;
      const query = cache.get(hash);
      if (query === undefined || this.answer(query) === undefined) continue;
      const document = query.state.data as Artifact | undefined;
      if (
        document?.id === id &&
        typeof document.issue_key === "string" &&
        typeof document.session_id !== "string" &&
        typeof document.name === "string" &&
        (kind === "artifact" || (document.issue_key === issueKey && document.slug === slug))
      ) {
        return { id, issueKey: document.issue_key, name: document.name };
      }
    }
    return undefined;
  }

  #noteRefusal(cache: QueryCache, query: Query, error: unknown, nextPage: boolean): void {
    const rollout = isNotOfferedYet(error);
    const kind = query.queryKey[0];
    const keys =
      rollout && (kind === "issue-summary" || kind === "doc-summary")
        ? []
        : otherReadsOf(cache, query).filter(
            ([other]) => !rollout || (other !== "issue-summary" && other !== "doc-summary")
          );
    const project =
      error instanceof ApiError && error.code === "PROJECT_NOT_FOUND"
        ? projectVisibilityOf(query.queryKey)
        : undefined;
    if (project !== undefined) keys.push(project);
    const refusalOrder = ++this.#order;
    const at = performance.timeOrigin + performance.now();
    ++this.revision;
    if (isInboxRead(query)) this.#inboxRefusedItself.add(query.queryHash);
    const membership = rollout ? undefined : issueThreadListMembership(query);
    if (membership !== undefined && membership.ids.size > 0) {
      const orders =
        this.#threadListRefusalOrders.get(membership.issue) ?? new Map<string, number>();
      for (const id of membership.ids) orders.set(id, refusalOrder);
      this.#threadListRefusalOrders.set(membership.issue, orders);
    }
    const refused = new Map([[query.queryHash, query.queryKey]]);
    for (const key of keys) refused.set(hashKey(key), key);
    for (const [hash, key] of refused) {
      const standing = this.#refused.get(hash);
      const other = cache.get(hash);
      const keepError = standing !== undefined && !isNotOfferedYet(standing.error);
      const projectRefusal = project !== undefined && hash === hashKey(project);
      const issueDocument =
        !rollout && key[0] === "artifact" && key.length === 2 && typeof key[1] === "string"
          ? this.#issueDocument(cache, refused, key[1])
          : undefined;
      this.#refused.set(hash, {
        at: keepError && rollout ? standing.at : at,
        error: keepError ? standing.error : error,
        issueDocument: issueDocument ?? standing?.issueDocument,
        key,
        nextPage:
          nextPage &&
          !projectRefusal &&
          standing?.nextPage !== false &&
          (other === undefined || this.#failed.get(other)?.nextPage !== false),
        refusalOrder: keepError && rollout ? standing.refusalOrder : refusalOrder,
        refused: true,
      });
    }
    if (!rollout && this.#listeners.size > 0) {
      this.#publish({ at, keys: [...refused.values()], refused: true });
    }
  }

  #answerKeys(cache: QueryCache, query: Query, nextPage: boolean): Map<string, QueryKey> {
    const keys = new Map([[query.queryHash, query.queryKey]]);
    if (nextPage) return keys;
    for (const key of equivalentItemReads(cache, query)) keys.set(hashKey(key), key);
    for (const read of inboxReadsBeside(cache, query)) {
      if (isInboxNumber(read) || !this.#inboxRefusedItself.has(read.queryHash)) {
        keys.set(read.queryHash, read.queryKey);
      }
    }
    const project = projectVisibilityOf(query.queryKey);
    if (project !== undefined) keys.set(hashKey(project), project);
    return keys;
  }

  #noteAnswer(cache: QueryCache, query: Query, started: ReadAttempt, nextPage: boolean): void {
    if (!nextPage) this.#answers.set(query, { ...started, data: query.state.data });
    if (this.#refused.size === 0 && this.#listeners.size === 0) return;
    if (query.queryKey[0] === membersReadFamily[0]) {
      const refused = this.#refusal(query.queryKey, query);
      if (refused !== undefined && started.order > refused.refusalOrder) ++this.revision;
      this.#answeredMembers.set(query, started.order);
    }
    const keys = this.#answerKeys(cache, query, nextPage);
    for (const hash of keys.keys()) {
      const refusal = this.#refused.get(hash);
      if (
        refusal !== undefined &&
        started.order > refusal.refusalOrder &&
        (!nextPage || refusal.nextPage)
      ) {
        this.#refused.delete(hash);
        this.#inboxRefusedItself.delete(hash);
        ++this.revision;
      }
    }
    if (!nextPage && this.#listeners.size > 0) {
      this.#publish({ at: started.at, keys: [...keys.values()], refused: false });
    }
  }
}

function failureOf(query: Query): FailedRead | undefined {
  const { error, status } = query.state;
  if (status !== "error") return undefined;
  return {
    error,
    nextPage: query.state.fetchMeta?.fetchMore !== undefined,
    refused: isReadRefusal(error),
  };
}

export function failedRead(client: QueryClient, queryKey: QueryKey): FailedRead | undefined {
  const query = client.getQueryCache().get(hashKey(queryKey));
  const failures = readFailures.get(client);
  const noted = failures?.failure(queryKey, query);
  if (noted !== undefined || query === undefined) return noted;
  return failures === undefined || query.meta?.live === true ? failureOf(query) : undefined;
}

export function readAnswerOrder(client: QueryClient, queryKey: QueryKey): number | undefined {
  const query = client.getQueryCache().get(hashKey(queryKey));
  return query === undefined ? undefined : readFailures.get(client)?.answer(query)?.order;
}

const listRecoveryOrders = new WeakMap<Query, number>();

export function watchListItemRecovery<T>(
  client: QueryClient,
  listHash: string,
  itemKeys: (data: T) => Iterable<QueryKey>,
  readItem: (key: QueryKey) => Promise<unknown> | undefined
): () => void {
  let pending: { data: T; order: number } | undefined;
  let running = false;
  const refusedBefore = (key: QueryKey, order: number) => {
    const refusal = failedRead(client, key);
    return (
      refusal?.refused === true &&
      refusal.refusalOrder !== undefined &&
      refusal.refusalOrder < order &&
      !isNotOfferedYet(refusal.error)
    );
  };
  const recover = async () => {
    while (pending !== undefined) {
      const answer = pending;
      const attempted = new Set<string>();
      for (const key of itemKeys(answer.data)) {
        if (pending !== answer) break;
        if (!refusedBefore(key, answer.order)) continue;
        const itemHash = hashKey(key);
        if (attempted.has(itemHash)) continue;
        attempted.add(itemHash);
        const out = readOut(client, key);
        if (out !== undefined) {
          await out.catch(() => undefined);
          if (pending !== answer || !refusedBefore(key, answer.order)) continue;
        }
        await readItem(key)?.catch(() => undefined);
      }
      if (pending === answer) pending = undefined;
    }
    running = false;
  };
  const stop = client.getQueryCache().subscribe((event) => {
    const { query } = event;
    if (query.queryHash !== listHash) return;
    if (event.type === "removed") pending = undefined;
    if (event.type !== "updated") return;
    if (event.action.type === "success" && event.action.manual === true) {
      pending = undefined;
      return;
    }
    if (!endsRead(event)) return;
    pending = undefined;
    if (
      event.action.type !== "success" ||
      !query.isActive() ||
      query.state.fetchMeta?.fetchMore !== undefined
    ) {
      return;
    }
    const listKey = query.queryKey;
    const order = readAnswerOrder(client, listKey);
    if (order === undefined || listRecoveryOrders.get(query) === order) return;
    if (failedRead(client, listKey)?.refused === true) return;
    const data = client.getQueryData<T>(listKey);
    if (data === undefined) return;
    listRecoveryOrders.set(query, order);
    pending = { data, order };
    if (running) return;
    running = true;
    queueMicrotask(() => void recover());
  });
  return () => {
    pending = undefined;
    stop();
  };
}

export function threadListRefusalOrder(
  client: QueryClient,
  issue: string,
  id: string | undefined
): number {
  return id === undefined ? 0 : (readFailures.get(client)?.threadListRefusalOrder(issue, id) ?? 0);
}

export function readRefusalRevision(client: QueryClient): number {
  return readFailures.get(client)?.revision ?? 0;
}

export function refusedArtifactIdsWithoutAddress(client: QueryClient): string[] {
  return readFailures.get(client)?.refusedArtifactIdsWithoutAddress() ?? [];
}

export function refusedIssueDocuments(
  client: QueryClient,
  issueKey: string
): ReadonlyMap<string, string> {
  return readFailures.get(client)?.refusedIssueDocuments(issueKey) ?? new Map();
}

export function subscribeReadAccess(client: QueryClient, receive: ReadAccessListener): () => void {
  return readFailures.get(client)?.subscribe(client.getQueryCache(), receive) ?? (() => {});
}

export function deferReadStart(client: QueryClient, queryKey: QueryKey): (() => void) | undefined {
  const query = client.getQueryCache().get(hashKey(queryKey));
  return query === undefined ? undefined : readFailures.get(client)?.deferStart(query);
}

export function beginReadAttempt(client: QueryClient, queryKey: QueryKey): ManualReadAttempt {
  return (
    readFailures.get(client)?.beginManual(queryKey) ?? { accept: () => true, refuse: () => {} }
  );
}

export function subscribeManualReadAccess(client: QueryClient, receive: () => void): () => void {
  return readFailures.get(client)?.subscribeManual(receive) ?? (() => {});
}

export function forgetReadAccess(client: QueryClient): void {
  readFailures.get(client)?.clear();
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

function nextAnswer(client: QueryClient, query: Query): Promise<void> {
  const cache = client.getQueryCache();
  const drawn = () => cache.get(query.queryHash) === query && query.isActive();
  if (!drawn()) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const stop = cache.subscribe((event) => {
    if (event.query !== query) return;
    const answered = endsRead(event) && failedRead(client, query.queryKey)?.refused !== false;
    if (!answered && drawn()) return;
    stop();
    resolve();
  });
  return promise;
}

export function untilAnswered(client: QueryClient, queryHash: string): Promise<void> {
  const query = client.getQueryCache().get(queryHash);
  return query !== undefined && failedRead(client, query.queryKey)?.refused === false
    ? nextAnswer(client, query)
    : Promise.resolve();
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

export async function askSignInAgain(client: QueryClient): Promise<void> {
  void client.cancelQueries({ queryKey: ["whoami"] });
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
  forgetReadAccess(client);
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
  for (const remove of readerReadRemovers) remove(client);
}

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
