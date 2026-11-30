import {
  focusManager,
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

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
 * - while the page is hidden (TanStack's `focusManager`, which reads `visibilitychange`), no
 *   query is fetched here and no timer is held: each keeps the fetch it owes, and the page shown
 *   again fetches each such query once, under these same rules. This holds for every fetch this
 *   scheduler starts, an owner's read among them;
 * - a target that gathers (`RefreshTarget.gather`: a label's names read, which an event names
 *   again) is held, with every other such target, until none has come for
 *   `REFRESH_GATHER_QUIET_MS`, and no longer than `REFRESH_GATHER_CAP_MS` after the first of them;
 *   they then refresh together, under these same rules, so the queries they reach are asked for
 *   in one turn, and a read that gathers its own requests (`referenceNameQuery`) sends one for
 *   them. A hidden page holds none, as it holds no timer, and the whole-cache refresh, which
 *   reaches every query they could, ends the gathering;
 * - any other query is fetched now.
 *
 * When a fetch takes longer than the interval, the in-flight rule wins: the next fetch starts when
 * it settles. A refresh is owed from the moment it is asked for - a gathered target's from the
 * moment the last target of its gathering came - and any fetch that begins later - one this
 * scheduler starts, a mount's, a mutation's - pays it. The live-owned queries (`meta.live`,
 * `api/live-socket.ts`) are never touched: their subscription keeps them current.
 */

/** The shortest gap between the starts of two fetches of one query that this scheduler starts. */
export const MIN_REFETCH_INTERVAL_MS = 1_000;

/** How long gathered targets (`RefreshTarget.gather`) are held with no new one before they
 *  refresh together. */
export const REFRESH_GATHER_QUIET_MS = 1_000;

/** The longest gathered targets are held from the first of them, while more keep coming. */
export const REFRESH_GATHER_CAP_MS = 3_000;

/**
 * Which queries a refresh reaches: every query `queryKey` matches (by prefix unless `exact`), and,
 * with `when`, only those whose answer it accepts. `when` runs against the query's data at the
 * flush, and against `undefined` for a query that holds none and is not fetching (an error, a
 * query never fetched); the query itself is beside it, for a test on the answer rather than the
 * body, such as a 404 a later event cannot change (`answeredNotFound`). For a query with a fetch
 * out - a first load or a refetch - it runs on the response that lands, not on the data that
 * response replaces, which is then fetched again if `when` accepts it; a body composed after the
 * event is not.
 *
 * With `gather`, the refresh is held, with every other target that gathers, until they have
 * stopped coming for `REFRESH_GATHER_QUIET_MS`, or `REFRESH_GATHER_CAP_MS` after the first: the
 * page then asks for them all at once, as of when the last of them came, so a query fetched since
 * owes nothing. `when` runs then, as for any other target.
 */
export interface RefreshTarget {
  readonly queryKey: QueryKey;
  readonly exact?: boolean;
  readonly when?: RefreshCheck;
  readonly gather?: boolean;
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

/** The gathered targets held (`RefreshTarget.gather`), merged by query key and `exact`
 *  (`HeldTarget`) in the order the first of each came, the moment the first of them came
 *  (`performance.now()`, which a step of the wall clock cannot move), the moment the last of them
 *  came (`Date.now()`, the clock a fetch's start is recorded by), and the timer that refreshes
 *  them. */
interface Gathering {
  readonly first: number;
  readonly held: Map<string, HeldTarget>;
  requestedAt: number;
  timer: number;
}

/** The gathered targets held under one query key and `exact` (`Gathering.held`): the queries they
 *  reach, and the checks of them all (`RefreshTarget.when`), any of which accepts a query; none
 *  once one of them came without a check, which accepts every query they reach. */
interface HeldTarget {
  readonly queryKey: QueryKey;
  readonly exact: boolean;
  whens: RefreshCheck[] | undefined;
}

// Per QueryClient, keyed by query hash: when each query's last fetch began (from the cache's
// `fetch` action), the moment each owed refresh was asked for, the timer that will start a
// refresh the interval holds back, and the checks waiting for the response of a fetch that is out
// (a first load or a refetch) to land. Every entry of a hash leaves when its query is removed,
// but for `owners`, the refresh listeners of each `ownQuery` owner, which their owners remove.
// `unhold` is the subscription to `focusManager` held while the hidden page holds a fetch back,
// and only then, so no client stays subscribed to the page's visibility once it owes nothing.
// `gathering` holds the gathered targets, while there are any.
interface SchedulerState {
  readonly started: Map<string, number>;
  readonly owed: Map<string, number>;
  readonly timers: Map<string, number>;
  readonly deferred: Map<string, DeferredCheck>;
  readonly owners: Map<string, Set<() => void>>;
  unhold: (() => void) | undefined;
  gathering: Gathering | undefined;
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

function schedulerFor(queryClient: QueryClient): SchedulerState {
  const existing = schedulers.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const state: SchedulerState = {
    deferred: new Map(),
    gathering: undefined,
    owed: new Map(),
    owners: new Map(),
    started: new Map(),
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
      state.started.delete(hash);
      forgive(state, hash);
      state.deferred.delete(hash);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      state.started.set(hash, Date.now());
      return;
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
    if (query.state.fetchStatus === "idle" && state.owed.has(hash) && !state.timers.has(hash)) {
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
  if (query.state.fetchStatus !== "idle" || state.timers.has(hash)) {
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
  // Clamped to the interval, so a wall clock stepped backwards never holds a refresh longer.
  const wait =
    started === undefined
      ? 0
      : Math.min(
          MIN_REFETCH_INTERVAL_MS,
          Math.max(0, started + MIN_REFETCH_INTERVAL_MS - Date.now())
        );
  if (wait > 0) {
    driveAfter(state, queryClient, hash, wait);
    return;
  }
  forgive(state, hash);
  void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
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

/**
 * Refreshes the queries `targets` reach, or, with no targets, every query the app holds but the
 * live-owned ones and GitHub reads (the whole-cache refresh after an incomplete replay), through
 * the rules above. A target that gathers (`RefreshTarget.gather`) is held with every other such
 * target and refreshed with them (`gather`), but while the page is hidden.
 */
export function refreshQueries(queryClient: QueryClient, targets?: readonly RefreshTarget[]): void {
  const state = schedulerFor(queryClient);
  if (targets === undefined) {
    // The whole-cache refresh reaches every query a held target could, so they end with it.
    window.clearTimeout(state.gathering?.timer);
    state.gathering = undefined;
    refreshReached(state, queryClient, undefined, Date.now());
    return;
  }
  // A hidden page holds no timer: there a gathered target refreshes at once, and each query it
  // reaches keeps the fetch it owes until the page is shown.
  const gathered: RefreshTarget[] = [];
  const immediate: RefreshTarget[] = [];
  for (const target of targets) {
    (target.gather === true ? gathered : immediate).push(target);
  }
  if (!focusManager.isFocused() || gathered.length === 0) {
    refreshReached(state, queryClient, targets, Date.now());
    return;
  }
  gather(state, queryClient, gathered);
  refreshReached(state, queryClient, immediate, Date.now());
}

/** Holds gathered `targets` (`RefreshTarget.gather`) with those already held, and refreshes them
 *  all once `REFRESH_GATHER_QUIET_MS` pass with no new one, or `REFRESH_GATHER_CAP_MS` after the
 *  first, whichever comes sooner. Targets of one query key and `exact` are held as one
 *  (`HeldTarget`), whose check accepts a query any of theirs accepts, and every query when one of
 *  them has none: so the refresh reaches and accepts the queries they would one by one, and
 *  scans the cache once for each key rather than once for each event. */
function gather(
  state: SchedulerState,
  queryClient: QueryClient,
  targets: readonly RefreshTarget[]
): void {
  const now = performance.now();
  const gathering: Gathering = state.gathering ?? {
    first: now,
    held: new Map(),
    requestedAt: 0,
    timer: 0,
  };
  state.gathering = gathering;
  gathering.requestedAt = Date.now();
  for (const target of targets) {
    const exact = target.exact === true;
    const key = hashKey([exact, target.queryKey]);
    const held = gathering.held.get(key);
    if (held === undefined) {
      gathering.held.set(key, {
        exact,
        queryKey: target.queryKey,
        whens: target.when === undefined ? undefined : [target.when],
      });
    } else if (target.when === undefined) {
      held.whens = undefined;
    } else {
      held.whens?.push(target.when);
    }
  }
  window.clearTimeout(gathering.timer);
  gathering.timer = window.setTimeout(
    () => {
      state.gathering = undefined;
      // Each held target reaches its queries as one: accepted where any of its checks accepts,
      // and always where it holds none.
      refreshReached(
        state,
        queryClient,
        [...gathering.held.values()].map(
          ({ exact, queryKey, whens }): RefreshTarget => ({
            exact,
            queryKey,
            when:
              whens === undefined
                ? undefined
                : (data, query, client) => whens.some((when) => when(data, query, client)),
          })
        ),
        gathering.requestedAt
      );
    },
    Math.min(REFRESH_GATHER_QUIET_MS, Math.max(0, gathering.first + REFRESH_GATHER_CAP_MS - now))
  );
}

/** Refreshes the queries `targets` reach, every query but the live-owned ones and GitHub reads
 *  with none, through the rules above, as asked for at `requestedAt`: what `refreshQueries` does
 *  with a target it holds back for no gathering. */
function refreshReached(
  state: SchedulerState,
  queryClient: QueryClient,
  targets: readonly RefreshTarget[] | undefined,
  requestedAt: number
): void {
  const cache = queryClient.getQueryCache();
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
  for (const query of accepted) {
    // A fetch begun after the request already answers it: one begun since the last gathered
    // target came, which is let go later.
    if ((state.started.get(query.queryHash) ?? requestedAt) <= requestedAt) {
      owe(state, query, requestedAt);
      drive(state, queryClient, query.queryHash);
    }
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
  }
}
