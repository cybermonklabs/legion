import {
  focusManager,
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { queryScreenState } from "../features/shell/useQueriesOnScreen";
import { ApiError } from "./client";
import { heldAfterSearchTimeout } from "./query-client";

/** Whether a query is owned by a live socket subscription (a delivery view) rather than refreshed
 *  by events. */
export function isLiveQuery(query: Pick<Query, "meta">): boolean {
  return query.meta?.live === true;
}

/** Whether a query reads GitHub (`meta.github`, `GITHUB` in `api/queries.ts`): no Dispatch event
 *  changes its answer, so the whole-cache refresh passes it by. */
export function isGitHubQuery(query: Pick<Query, "meta">): boolean {
  return query.meta?.github === true;
}

/** Whether a query is a question-map read of a source that is no document (`meta.sourceBinding`,
 *  `questionsQuery` in `features/refs/reference-target.ts`): it says only which document that
 *  source's text belongs to, for a text whose document no read named, and is read once per such
 *  source the page shows. The whole-cache refresh passes it by, as it passes GitHub's, so a page
 *  of many `#id` texts held that way reads each shown document's map once rather than one binding
 *  per text: the reads that answered the page's texts are refreshed and name each text's document
 *  again, every document's own map is refreshed, and a text held from a live frame or an older
 *  Dispatch's answer keeps the binding it has. An explicit target - a change of project access
 *  (`questionMapTargets`) - still reaches it. */
export function isSourceBindingQuery(query: Pick<Query, "meta">): boolean {
  return query.meta?.sourceBinding === true;
}

/** Whether a query's last answer was a 404: the record it reads does not exist. A refresh that
 *  only the event creating that record could change asks it no further (`RefreshTarget.when`). */
export function answeredNotFound(query: Pick<Query, "state">): boolean {
  return query.state.error instanceof ApiError && query.state.error.status === 404;
}

/**
 * The one refresh scheduler: what happens to the queries an event batch names (`api/event-feed.ts`
 * asks, `api/event-refresh.ts` decides which), and to the reads an owner of a query asks for
 * (`ownQuery`). It never cancels a request, and it fetches one query at most once a second:
 *
 * - an inactive query is marked stale only, and fetches when something mounts it; a query an
 *   owner holds, which no enabled observer renders, fetches only when its owner reads it; a
 *   static query, and a search whose last answer was that it ran past the server's bound
 *   (`heldAfterSearchTimeout` in `api/query-client.ts`), is marked stale only, and is never
 *   fetched here, so such a search is never sent again on its own and fetches when the reader
 *   asks for it again;
 * - a query already fetching is fetched again once that fetch settles, so the answer composed
 *   after the event is the one shown, and the response already on its way is never discarded;
 * - a query whose last fetch began less than `MIN_REFETCH_INTERVAL_MS` ago is fetched at that
 *   start plus the interval;
 *   a read whose query opts into `refreshAfterSettle` keeps the interval after it settles instead;
 * - while the page is hidden (TanStack's `focusManager`, which reads `visibilitychange`), no
 *   query is fetched here and no timer is held: each keeps the fetch it owes, and the page shown
 *   again fetches each such query once, under these same rules. This holds for every fetch this
 *   scheduler starts, an owner's read among them;
 * - any other query is fetched now.
 *
 * When a fetch takes longer than the interval, the in-flight rule wins: the next fetch starts when
 * it settles. A refresh is owed from the moment it is asked for, and any fetch that begins later -
 * one this scheduler starts, a mount's, a mutation's - pays it, except for a read of an infinite
 * query's next or previous page (`fetchNextPage`, TanStack's `fetchMore`). That read does not
 * refresh pages already held. A new comment thread can precede the cursor while the Conversation
 * walks its pages (`features/conversation/conversation-comments.ts`), so only a fetch from the
 * first page can read it. The live-owned queries
 * (`meta.live`, `api/live-socket.ts`) are never touched: their subscription keeps them current.
 */

/** The shortest gap between the starts of two fetches of one query that this scheduler starts. */
export const MIN_REFETCH_INTERVAL_MS = 1_000;

/**
 * Which queries a refresh reaches: every query `queryKey` matches (by prefix unless `exact`), and,
 * with `when`, only those whose answer it accepts. `when` runs against the query's data at the
 * flush, and against `undefined` for a query that holds none and is not fetching (an error, a
 * query never fetched); the query itself is beside it, for a test on the answer rather than the
 * body, such as a 404 a later event cannot change (`answeredNotFound`). For a query with a fetch
 * out - a first load or a refetch - it runs on the response that lands, not on the data that
 * response replaces, which is then fetched again if `when` accepts it; a body composed after the
 * event is not.
 */
export interface RefreshTarget {
  readonly queryKey: QueryKey;
  readonly exact?: boolean;
  readonly when?: RefreshCheck;
}

/** A test of one query's answer (`RefreshTarget.when`): its data, the query, and the client the
 *  refresh runs on, which `refreshQueries` always hands it; a test called apart from a refresh may
 *  be handed none. A check may do more than answer: it may wait on that client for another
 *  query's answer, and then ask for a refresh of its own (`refreshQueries`), after the refresh
 *  that called it has ended. */
export type RefreshCheck = (data: unknown, query: Query, client?: QueryClient) => boolean;

interface DeferredCheck {
  readonly requestedAt: number;
  readonly when: readonly RefreshCheck[];
}

// Per QueryClient, keyed by query hash: when each query's last fetch began (from the cache's
// `fetch` action), the moment each owed refresh was asked for, the timer that will start a
// refresh the interval holds back, and the checks waiting for the response of a fetch that is out
// (a first load or a refetch) to land. Every entry of a hash leaves when its query is removed,
// but for `owners`, the refresh listeners of each `ownQuery` owner, which their owners remove.
// `unhold` is the subscription to `focusManager` held while the hidden page holds a fetch back,
// and only then, so no client stays subscribed to the page's visibility once it owes nothing.
interface SchedulerState {
  readonly started: Map<string, number>;
  readonly settled: Map<string, number>;
  readonly owed: Map<string, number>;
  readonly timers: Map<string, number>;
  readonly focusPending: Set<string>;
  readonly deferred: Map<string, DeferredCheck>;
  readonly owners: Map<string, Set<() => void>>;
  unhold: (() => void) | undefined;
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

/** Whether an event's refresh of `query` is still owed (`owe`) or waits on the fetch it has out
 *  (a deferred check): its data may then be older than an event already asked for, though no
 *  stale mark says so, since a fetch begun before the event clears that mark when it lands. */
export function owesRefresh(queryClient: QueryClient, query: Pick<Query, "queryHash">): boolean {
  const state = schedulers.get(queryClient);
  return (
    state !== undefined && (state.owed.has(query.queryHash) || state.deferred.has(query.queryHash))
  );
}

/** How many reads this scheduler owes a fetch it has not started (`owe`): each held back by the
 *  one-a-second rule, by a fetch of it still out, or by a hidden page. The test build's activity
 *  reading counts them (`api/query-activity.ts`): each starts a read with no further event. */
export function owedRefreshes(queryClient: QueryClient): number {
  return schedulers.get(queryClient)?.owed.size ?? 0;
}

function schedulerFor(queryClient: QueryClient): SchedulerState {
  const existing = schedulers.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const state: SchedulerState = {
    deferred: new Map(),
    focusPending: new Set(),
    owed: new Map(),
    owners: new Map(),
    started: new Map(),
    settled: new Map(),
    timers: new Map(),
    unhold: undefined,
  };
  schedulers.set(queryClient, state);
  const cache = queryClient.getQueryCache();
  // One subscription for the client, not one per query, so nothing can be stranded.
  cache.subscribe((change) => {
    const query = change.query;
    const hash = query.queryHash;
    if (change.type === "removed") {
      window.clearTimeout(state.timers.get(hash));
      state.timers.delete(hash);
      state.focusPending.delete(hash);
      state.started.delete(hash);
      state.settled.delete(hash);
      forgive(state, hash);
      state.deferred.delete(hash);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      // A next or previous page's read starts no fetch of the pages the query holds.
      if (action.meta?.fetchMore === undefined) {
        state.started.set(hash, Date.now());
      }
      return;
    }
    if (
      query.meta?.refreshAfterSettle === true &&
      (action.type === "error" || (action.type === "success" && action.manual !== true))
    ) {
      state.settled.set(hash, Date.now());
    }
    if (action.type === "error") {
      // A first load that failed has no body to judge: the query shows its error and retries on
      // its own terms. A refetch that failed leaves the data it would have replaced on screen,
      // which is judged instead.
      const check = state.deferred.get(hash);
      state.deferred.delete(hash);
      const data = query.state.data;
      if (data !== undefined && check?.when.some((when) => when(data, query)) === true) {
        owe(state, query, check.requestedAt);
      }
    }
    if (action.type === "success" && action.manual !== true) {
      const check = state.deferred.get(hash);
      if (check !== undefined) {
        state.deferred.delete(hash);
        const started = state.started.get(hash);
        const composedAfter = started !== undefined && started > check.requestedAt;
        if (!composedAfter && check.when.some((when) => when(query.state.data, query))) {
          owe(state, query, check.requestedAt);
        }
      }
    }
    // A query that owes a refresh settled: drive it, outside this notification, since the cache
    // is still dispatching the action that settled it.
    if (
      query.state.fetchStatus === "idle" &&
      state.owed.has(hash) &&
      !state.timers.has(hash) &&
      !state.focusPending.has(hash)
    ) {
      driveAfter(state, queryClient, hash, 0);
    }
  });
  return state;
}

/**
 * Starts recording when each query's fetches begin, so the first refresh after a page's own loads
 * already keeps the interval. `useEventFeed` calls it once it subscribes; `refreshQueries`
 * starts it too, for any caller that has not.
 */
export function trackQueryFetches(queryClient: QueryClient): void {
  schedulerFor(queryClient);
}

/** An owner's hold on one query (`ownQuery`). */
export interface QueryOwner {
  /** Asks for a fetch begun from now, under the scheduler's rules: now, when the fetch out
   *  settles, or when the second since the last fetch began ends. It announces no refresh. */
  readonly read: () => void;
  /** Lets the query go, once: no listener call after it, and a read it asked for that is still
   *  waiting is dropped, unless another owner still holds the query or an enabled observer
   *  renders it. Its holder calls `read` no more after it, as the Steps tab clears its timers in
   *  the same cleanup. */
  readonly stop: () => void;
}

/**
 * Hands the query `queryKey` names exactly to an owner that reads it on its own terms, until
 * `stop`. `onRefresh` runs each time a refresh reaches the query - a target naming it exactly or
 * by a prefix, or a refresh of the whole cache - which the query's state cannot tell the owner: a
 * query already marked stale takes the mark again with no change to announce. The refresh itself
 * fetches nothing for a query no enabled observer renders; the owner's `read` does, through the
 * same rules as every other fetch this scheduler starts, so its reads too never cancel a request
 * and come at most once a second. The Steps tab's catch-up is that owner
 * (`features/steps/StepsTab.tsx`).
 */
export function ownQuery(
  queryClient: QueryClient,
  queryKey: QueryKey,
  onRefresh: () => void
): QueryOwner {
  const state = schedulerFor(queryClient);
  const hash = hashKey(queryKey);
  const owners = state.owners.get(hash) ?? new Set<() => void>();
  state.owners.set(hash, owners);
  // A listener of this hold's own, so two holds that pass one function stay two.
  const listener = () => onRefresh();
  owners.add(listener);
  return {
    read: () => {
      const requestedAt = Date.now();
      state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
      drive(state, queryClient, hash);
    },
    stop: () => {
      owners.delete(listener);
      if (owners.size === 0) {
        state.owners.delete(hash);
      }
    },
  };
}

/** Marks a query stale and, while something renders it or a fetch of it is out, records that it
 *  owes a fetch begun after `requestedAt`. A fetch out settles by clearing the stale mark, so the
 *  debt is what keeps the query stale when nothing renders it once that fetch lands (`drive`). A
 *  static query and a search held after its timeout (`heldAfterSearchTimeout`) owe nothing. */
function owe(state: SchedulerState, query: Query, requestedAt: number): void {
  query.invalidate();
  if (
    query.isStatic() ||
    heldAfterSearchTimeout(query) ||
    (!query.isActive() && query.state.fetchStatus === "idle")
  ) {
    return;
  }
  const hash = query.queryHash;
  state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
}

/** Starts the fetch a query owes, now or once the in-flight, interval and hidden-page rules allow
 *  it. */
function drive(state: SchedulerState, queryClient: QueryClient, hash: string): void {
  const requestedAt = state.owed.get(hash);
  const query = queryClient.getQueryCache().get(hash);
  if (requestedAt === undefined || query === undefined) {
    return;
  }
  const started = state.started.get(hash);
  if (started !== undefined && started > requestedAt) {
    // A fetch begun after the request already answers it, whoever started it.
    forgive(state, hash);
    return;
  }
  if (
    query.state.fetchStatus !== "idle" ||
    state.timers.has(hash) ||
    state.focusPending.has(hash)
  ) {
    // In flight: the cache subscription drives it again when it settles. Or already scheduled.
    return;
  }
  if (
    (!query.isActive() && !state.owners.has(hash)) ||
    query.isStatic() ||
    heldAfterSearchTimeout(query)
  ) {
    // Nothing renders it and no owner holds it, or it was left while it waited: the fetch that
    // settled since the request cleared its stale mark, so it is marked stale again and fetches
    // when it mounts. Nor is a static query fetched here, or a search whose fetch out at the
    // request answered that it ran past the server's bound (`heldAfterSearchTimeout`), which
    // fetches when the reader asks for it again.
    forgive(state, hash);
    query.invalidate();
    return;
  }
  if (!focusManager.isFocused()) {
    // The page is hidden: the query keeps its debt, and the page shown again fetches it.
    holdUntilShown(state, queryClient);
    return;
  }
  const wait = refreshWait(state, hash, Date.now());
  if (wait > 0) {
    driveAfter(state, queryClient, hash, wait);
    return;
  }
  forgive(state, hash);
  void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
}

function refreshWait(state: SchedulerState, hash: string, now: number): number {
  const lastRead = Math.max(
    state.started.get(hash) ?? -Infinity,
    state.settled.get(hash) ?? -Infinity
  );
  // Clamped to the interval, so a wall clock stepped backwards never holds a refresh longer.
  return Math.min(MIN_REFETCH_INTERVAL_MS, Math.max(0, lastRead + MIN_REFETCH_INTERVAL_MS - now));
}

/** The Inbox's asks and threads share a transport only if their fetches start in one turn.
 *  Wait until every selected half can read without breaking its own refresh interval. */
function driveInboxTogether(
  state: SchedulerState,
  queryClient: QueryClient,
  queries: readonly Query[],
  minimumWait = 0
): void {
  const cache = queryClient.getQueryCache();
  const now = Date.now();
  let wait = minimumWait;
  for (const { queryHash: hash } of queries) {
    wait = Math.max(wait, refreshWait(state, hash, now));
    window.clearTimeout(state.timers.get(hash));
    state.timers.delete(hash);
    state.focusPending.add(hash);
  }
  const fetch = () => {
    for (const query of queries) {
      const hash = query.queryHash;
      if (cache.get(hash) !== query) continue;
      state.focusPending.delete(hash);
      drive(state, queryClient, hash);
    }
  };
  if (wait === 0) fetch();
  else window.setTimeout(fetch, wait);
}

/** Subscribes, once, to the page's visibility while the hidden page holds a fetch back; the page
 *  shown again drops the subscription and drives every query that still owes a fetch. */
function holdUntilShown(state: SchedulerState, queryClient: QueryClient): void {
  if (state.unhold !== undefined) {
    return;
  }
  state.unhold = focusManager.subscribe((focused) => {
    if (!focused) {
      return;
    }
    state.unhold?.();
    state.unhold = undefined;
    for (const hash of [...state.owed.keys()]) {
      drive(state, queryClient, hash);
    }
  });
}

/** Drops the fetch a query owes, and with the last one the subscription the hidden page held
 *  (`holdUntilShown`), so no client stays subscribed to the page's visibility once it owes no
 *  fetch. */
function forgive(state: SchedulerState, hash: string): void {
  state.owed.delete(hash);
  if (state.owed.size === 0 && state.unhold !== undefined) {
    state.unhold();
    state.unhold = undefined;
  }
}

/** Schedules `drive` for a query `ms` from now, holding its timer until then. */
function driveAfter(
  state: SchedulerState,
  queryClient: QueryClient,
  hash: string,
  ms: number
): void {
  state.timers.set(
    hash,
    window.setTimeout(() => {
      state.timers.delete(hash);
      drive(state, queryClient, hash);
    }, ms)
  );
}

/** A visibility read can wait for the event batch, or use a read already planned or out. It
 *  cannot pay for an event that arrives after its request starts. Drive all delayed reads in
 *  the same turn so the asks and threads halves can share one Inbox request. */
export function refreshOnFocus(
  queryClient: QueryClient,
  queryKeys: readonly QueryKey[],
  delay: number
): void {
  const state = schedulerFor(queryClient);
  const cache = queryClient.getQueryCache();
  const pending: Query[] = [];
  for (const queryKey of queryKeys) {
    const query = cache.find({ exact: true, queryKey });
    if (query === undefined || !query.isActive() || query.state.fetchStatus !== "idle") continue;
    const { staleTime } = queryClient.defaultQueryOptions({ queryKey });
    const maxAge = typeof staleTime === "function" ? staleTime(query) : staleTime;
    if (query.state.status !== "error" && !query.isStaleByTime(maxAge)) continue;
    const hash = query.queryHash;
    if (state.focusPending.has(hash)) continue;
    // An already owed half must wait beside its peer when a hidden page becomes visible.
    if (!state.owed.has(hash)) owe(state, query, Date.now());
    if (!state.owed.has(hash)) continue;
    state.focusPending.add(hash);
    pending.push(query);
  }
  if (pending.length !== 0) driveInboxTogether(state, queryClient, pending, delay);
}

/**
 * Refreshes the queries `targets` reach, or, with no targets, every query the app holds but the
 * live-owned ones, GitHub reads and the question-map reads of a source's binding (the whole-cache
 * refresh after an incomplete replay), through the rules above. The queries a component reports
 * on screen (`queryScreenState`) come first, then the rest, each part in the order it was reached.
 */
export function refreshQueries(queryClient: QueryClient, targets?: readonly RefreshTarget[]): void {
  const state = schedulerFor(queryClient);
  const cache = queryClient.getQueryCache();
  const requestedAt = Date.now();
  // One entry per query, however many targets reach it: `true` when one reaches it whatever its
  // data, else every predicate that does.
  const reached = new Map<Query, true | RefreshCheck[]>();
  if (targets === undefined) {
    for (const query of cache.getAll()) {
      // No Dispatch event changes GitHub's answer. Explicit refreshes, window focus and each
      // GitHub query's own interval while the page is shown read it, rather than every incomplete
      // replay.
      if (isGitHubQuery(query)) {
        continue;
      }
      // A source's binding: `isSourceBindingQuery` says why the refresh passes it by.
      if (isSourceBindingQuery(query)) {
        continue;
      }
      reached.set(query, true);
    }
  } else {
    for (const target of targets) {
      // Each check is handed this client, whenever it runs: at once below, or on the response of
      // a fetch out, which the cache's subscription judges it by.
      const { when } = target;
      const check: RefreshCheck | undefined =
        when === undefined ? undefined : (data, query) => when(data, query, queryClient);
      for (const query of cache.findAll({ exact: target.exact, queryKey: target.queryKey })) {
        const current = reached.get(query);
        if (current === true) {
          continue;
        }
        reached.set(query, check === undefined ? true : [...(current ?? []), check]);
      }
    }
  }
  // Judge all checks ready now before any mark or fetch, so this refresh's marks decide none.
  // A check with a fetch out is judged on its answer, after this refresh's marks.
  const accepted: Query[] = [];
  for (const [query, condition] of reached) {
    if (isLiveQuery(query)) {
      continue;
    }
    if (condition !== true) {
      // A fetch is out: its response replaces the data here, so the test waits for it.
      if (query.state.fetchStatus !== "idle") {
        const pending = state.deferred.get(query.queryHash);
        state.deferred.set(query.queryHash, {
          requestedAt: Math.max(pending?.requestedAt ?? requestedAt, requestedAt),
          when: [...(pending?.when ?? []), ...condition],
        });
        continue;
      }
      if (!condition.some((when) => when(query.state.data, query))) {
        continue;
      }
    }
    accepted.push(query);
  }
  // A refresh's reads may be sent a few at a time, in the order it owes them: what the reader sees
  // goes first. The sort is stable, so each part keeps its order.
  accepted.sort(
    (first, second) =>
      Number(queryScreenState(queryClient, second.queryHash) === "on") -
      Number(queryScreenState(queryClient, first.queryHash) === "on")
  );
  const inbox = focusManager.isFocused()
    ? accepted.filter(
        (query) =>
          query.meta?.sharesInboxRead === true &&
          query.isActive() &&
          query.state.fetchStatus === "idle" &&
          !state.focusPending.has(query.queryHash)
      )
    : [];
  const together = inbox.length > 1 ? new Set(inbox) : undefined;
  for (const query of accepted) {
    owe(state, query, requestedAt);
    if (!together?.has(query)) drive(state, queryClient, query.queryHash);
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
  }
  if (together !== undefined) driveInboxTogether(state, queryClient, inbox);
}
