import {
  CancelledError,
  focusManager,
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { queryScreenState } from "../features/shell/useQueriesOnScreen";
import { ApiError } from "./client";
import { heldAfterSearchTimeout } from "./query-client";
import {
  callerRead,
  fetchOut,
  fetchOutComposesAfterNow,
  promoteFetchOut,
  readFetchMeta,
  retargetFetchOut,
} from "./read-purpose";
import type { ReadOrigin, ReadRequestContext } from "./request-context";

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
 *   owner holds, which no enabled observer renders, fetches only when its owner reads it or opens
 *   its view (`QueryOwner`); a static query, and a search whose last answer was that it ran past
 *   the server's bound (`heldAfterSearchTimeout` in `api/query-client.ts`), is marked stale only,
 *   and is never fetched here, so such a search is never sent again on its own and fetches when
 *   the reader asks for it again;
 * - a query already fetching is fetched again once that fetch settles, so the answer composed
 *   after the event is the one shown, and the response already on its way is never discarded;
 *   but a whole-query background read out that no person's read has met and that has composed
 *   nothing of its answer yet - one that still waits for its start, say - answers a targeted
 *   refresh itself (below);
 * - a query whose last fetch began less than `MIN_REFETCH_INTERVAL_MS` ago is fetched at that
 *   start plus the interval;
 * - while the page is hidden (TanStack's `focusManager`, which reads `visibilitychange`), no
 *   query is fetched here and no timer is held: each keeps the fetch it owes, and the page shown
 *   again fetches each such query once, under these same rules. This holds for every fetch this
 *   scheduler starts, an owner's read among them;
 * - any other query is fetched now.
 *
 * When a fetch takes longer than the interval, the in-flight rule wins: the next fetch starts when
 * it settles. A refresh is owed from the moment it is asked for, and any whole-query fetch that
 * begins later - one this scheduler starts, a mount's, a mutation's - pays it only once it answers.
 * Cancellation without a whole-query replacement leaves it owed. An infinite query's next or
 * previous page (`fetchNextPage`, TanStack's `fetchMore`) pays nothing: it refreshes no held pages.
 * A new comment thread can precede the cursor while the Conversation walks its pages
 * (`features/conversation/conversation-comments.ts`), so only a fetch from the first page can read
 * it. The live-owned queries (`meta.live`, `api/live-socket.ts`) are never touched: their
 * subscription keeps them current.
 *
 * Every fetch it starts says in TanStack's fetch metadata what it reads for
 * (`api/read-purpose.ts`). It is a background read, with where its debt came from: `recovery` for
 * the whole-cache refresh after an incomplete replay, `targeted` for every other refresh - an
 * event's targets, an owner's read - and for a query that owes both when its fetch starts. A fetch
 * that an owner's view opens on a query that holds no data is not (`QueryOwner.open`): the person
 * who opened the view waits on it, so it takes the read of the call that opened the view
 * (`callerRead`), and a background read of the query out is promoted (`promoteFetchOut`). The
 * owner's later reads, made while the query holds data, are background reads. A targeted refresh
 * that finds a whole-query background read out, `targeted` or `recovery`, which no person's read
 * has met and which has composed nothing of its answer yet - it still waits for its start, say -
 * has that read cover it (`retargetFetchOut`): its answer is composed after the refresh was asked,
 * so no fetch follows if it answers. Cancellation restores the debt unless a newer whole-query
 * fetch covers it. A read that has begun to compose pays nothing, and a fetch follows it.
 * The refresh also moves a recovery read out to `targeted`, whether or not that read pays, so what
 * is left of it waits for the background budget before the replay's backlog. A recovery fetch the
 * network paused as it started has no read yet.
 * The refresh marks it, so it waits as a targeted read once the network returns. It pays nothing,
 * since it may be given up before it runs, so a fetch follows it, as one follows any fetch the
 * network paused before its read was decided. A target that tests the answer (`RefreshTarget.when`)
 * of a query whose fetch out composes its whole answer after the refresh was asked
 * (`fetchOutComposesAfterNow`) tests the query's data at the refresh, as for an idle query.
 * Accepted, the query is refreshed as any target's is. Rejected, it is left alone and owes nothing,
 * since that fetch's answer is composed after the refresh anyway.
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
 * event is not. A fetch out that composes its whole answer after the event
 * (`fetchOutComposesAfterNow`) is the exception: `when` runs at the flush, on the data that fetch
 * replaces, as for a query with none out.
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

/** Debt covered until a whole-query fetch answers; cancellation without a replacement restores it. */
interface CoveredRefresh {
  readonly request: Promise<unknown>;
  requestedAt: number;
  origin: ReadOrigin;
  opened: ReadRequestContext | undefined;
}

// Per QueryClient, keyed by query hash: when each query's last fetch began (from the cache's
// `fetch` action), the moment each owed refresh was asked for and where it came from, the debts
// covered by fetches that have not answered yet, the read an owner's view asked it for as it opened
// (`QueryOwner.open`), the timer that will start a refresh the interval holds back, and the checks
// waiting for the response of a fetch that is out (a first load or a refetch) to land. Every entry
// leaves when its query is removed, but for `owners`, whose listeners their owners remove. `unhold`
// is the subscription to `focusManager` held while the hidden page holds a fetch back, and only
// then, so no client stays subscribed to the page's visibility once it owes nothing.
interface SchedulerState {
  readonly covered: Map<string, CoveredRefresh>;
  readonly started: Map<string, number>;
  readonly owed: Map<string, number>;
  readonly origins: Map<string, ReadOrigin>;
  readonly opened: Map<string, ReadRequestContext>;
  readonly timers: Map<string, number>;
  readonly deferred: Map<string, DeferredCheck>;
  readonly owners: Map<string, Set<() => void>>;
  unhold: (() => void) | undefined;
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

function schedulerFor(queryClient: QueryClient): SchedulerState {
  const existing = schedulers.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const state: SchedulerState = {
    covered: new Map(),
    deferred: new Map(),
    opened: new Map(),
    origins: new Map(),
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
      state.covered.delete(hash);
      forgive(state, hash);
      state.deferred.delete(hash);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      // The retryer is installed after the fetch notice. Inspect its native promise once the
      // fetch call returns, before an answer can settle it.
      if (state.owed.has(hash)) {
        queueMicrotask(() => {
          if (cache.get(hash) === query) drive(state, queryClient, hash);
        });
      }
      // A next or previous page's read starts no fetch of the pages the query holds.
      if (action.meta?.fetchMore === undefined) {
        state.started.set(hash, Date.now());
      }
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
        owe(state, query, check.requestedAt, "targeted");
      }
    }
    if (action.type === "success" && action.manual !== true) {
      const check = state.deferred.get(hash);
      if (check !== undefined) {
        state.deferred.delete(hash);
        const started = state.started.get(hash);
        const composedAfter = started !== undefined && started > check.requestedAt;
        if (!composedAfter && check.when.some((when) => when(query.state.data, query))) {
          owe(state, query, check.requestedAt, "targeted");
        }
      }
    }
    // Keep unpaid debt stale even if this answer only appended a page. Arm the drive before
    // invalidating, since invalidation notifies the cache again.
    if (query.state.fetchStatus === "idle" && state.owed.has(hash)) {
      if (!state.timers.has(hash)) driveAfter(state, queryClient, hash, 0);
      query.invalidate();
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
   *  settles, or when the second since the last fetch began ends. It announces no refresh. The
   *  fetch is a background read. */
  readonly read: () => void;
  /** Asks for that fetch as `read` does, as the owner's view opens and draws the query. While the
   *  query holds no data, the person who opened the view waits on it. So the fetch takes the read
   *  of the call that opened the view (`callerRead`), and a background read of the query out is
   *  promoted (`promoteFetchOut`), where the query still holds no data as that fetch starts. Where
   *  the query holds data by then, the fetch is a background read, as `read`'s is. */
  readonly open: () => void;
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
 * fetches nothing for a query no enabled observer renders; the owner's `read` and `open` do,
 * through the same rules as every other fetch this scheduler starts, so its reads too never cancel
 * a request and come at most once a second. The Steps tab's catch-up is that owner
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
  const read = () => {
    recordDebt(state, hash, Date.now(), "targeted");
    drive(state, queryClient, hash);
  };
  return {
    open: () => {
      const caller = callerRead(queryClient);
      if (caller.purpose !== "background") state.opened.set(hash, caller);
      read();
    },
    read,
    stop: () => {
      owners.delete(listener);
      if (owners.size === 0) {
        state.owners.delete(hash);
      }
    },
  };
}

/** Records the latest unpaid refresh request; a targeted origin wins. */
function recordDebt(
  state: SchedulerState,
  hash: string,
  requestedAt: number,
  origin: ReadOrigin
): void {
  state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
  if (state.origins.get(hash) !== "targeted") state.origins.set(hash, origin);
}

/** Marks a query stale and, while something renders it or a fetch of it is out, records that it
 *  owes a fetch begun after `requestedAt`, for a refresh that came from `origin`: a query that
 *  owes a targeted refresh owes a targeted fetch, whatever else it owes. A fetch out settles by
 *  clearing the stale mark, so the debt is what keeps the query stale when nothing renders it once
 *  that fetch lands (`drive`). A static query and a search held after its timeout
 *  (`heldAfterSearchTimeout`) owe nothing. */
function owe(state: SchedulerState, query: Query, requestedAt: number, origin: ReadOrigin): void {
  query.invalidate();
  if (
    query.isStatic() ||
    heldAfterSearchTimeout(query) ||
    (!query.isActive() && query.state.fetchStatus === "idle")
  ) {
    return;
  }
  recordDebt(state, query.queryHash, requestedAt, origin);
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
  // While the query holds no data, the person who opened an owner's view waits on its fetch
  // (`QueryOwner.open`).
  const opened = query.state.data === undefined ? state.opened.get(hash) : undefined;
  if (query.state.fetchStatus !== "idle") {
    // A whole-query fetch begun after the debt, or retargeted before composition, can cover it.
    // Only that fetch's native promise can pay it; Query.fetch's async promise adopts replacements.
    // A targeted request still moves a recovery read ahead of the replay's backlog even where it
    // cannot cover the debt. A person's open also promotes the fetch out.
    const request = query.promise;
    const retargeted =
      state.origins.get(hash) === "targeted" && retargetFetchOut(queryClient, query);
    if (
      request !== undefined &&
      (retargeted ||
        (query.state.fetchMeta?.fetchMore === undefined &&
          started !== undefined &&
          started > requestedAt))
    ) {
      const origin = state.origins.get(hash) ?? "targeted";
      forgive(state, hash);
      coverRefresh(state, queryClient, query, { opened, origin, request, requestedAt });
    }
    if (opened !== undefined) promoteFetchOut(queryClient, query);
    return;
  }
  if (state.timers.has(hash)) {
    // Already scheduled.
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
  const origin = state.origins.get(hash) ?? "targeted";
  forgive(state, hash);
  const fetched = query.fetch(undefined, {
    cancelRefetch: false,
    meta: readFetchMeta(opened ?? { origin, purpose: "background" }),
  });
  const request = query.promise ?? fetched;
  coverRefresh(state, queryClient, query, { opened, origin, request, requestedAt });
  void fetched.catch(() => undefined);
}

/** Holds debt apart from later requests until its fetch, or a whole-query replacement, answers. */
function coverRefresh(
  state: SchedulerState,
  queryClient: QueryClient,
  query: Query,
  cover: CoveredRefresh
): void {
  const hash = query.queryHash;
  const existing = state.covered.get(hash);
  if (existing?.request === cover.request) {
    existing.requestedAt = Math.max(existing.requestedAt, cover.requestedAt);
    if (cover.origin === "targeted") existing.origin = "targeted";
    existing.opened ??= cover.opened;
    return;
  }
  state.covered.set(hash, cover);
  const settled = (error?: unknown) => {
    // An older fetch must not drop a newer fetch's cover.
    if (state.covered.get(hash) === cover) state.covered.delete(hash);
    if (!(error instanceof CancelledError) || queryClient.getQueryCache().get(hash) !== query) {
      return;
    }
    const request = fetchOut(query);
    if (
      request !== undefined &&
      request !== cover.request &&
      query.state.fetchMeta?.fetchMore === undefined
    ) {
      // This newer whole-query fetch began after the debt covered by its predecessor. Keep that
      // debt covered without touching later requests that still owe a fresh answer.
      coverRefresh(state, queryClient, query, { ...cover, request });
      return;
    }
    // A cancelled fetch's start is no answer to its restored debt. Keep that start for the
    // minimum interval, but do not let it cover the same debt again.
    recordDebt(
      state,
      hash,
      Math.max(cover.requestedAt, state.started.get(hash) ?? cover.requestedAt),
      cover.origin
    );
    if (cover.opened !== undefined && !state.opened.has(hash)) {
      state.opened.set(hash, cover.opened);
    }
    if (query.state.fetchStatus === "idle" && !state.timers.has(hash)) {
      driveAfter(state, queryClient, hash, 0);
    }
    query.invalidate();
  };
  void cover.request.then(() => settled(), settled);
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
  state.origins.delete(hash);
  state.opened.delete(hash);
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
 * live-owned ones, GitHub reads and the question-map reads of a source's binding (the whole-cache
 * refresh after an incomplete replay), through the rules above. The queries a component reports
 * on screen (`queryScreenState`) come first, then the rest, each part in the order it was reached.
 */
export function refreshQueries(queryClient: QueryClient, targets?: readonly RefreshTarget[]): void {
  const state = schedulerFor(queryClient);
  const cache = queryClient.getQueryCache();
  const requestedAt = Date.now();
  const origin: ReadOrigin = targets === undefined ? "recovery" : "targeted";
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
  // A check with a fetch out is judged on its answer, after this refresh's marks, unless that
  // fetch composes its whole answer after now.
  const accepted: Query[] = [];
  for (const [query, condition] of reached) {
    if (isLiveQuery(query)) {
      continue;
    }
    if (condition !== true) {
      // A fetch is out: its response replaces the data here, so the test waits for it. A fetch
      // that composes its whole answer after now (`fetchOutComposesAfterNow`) brings an answer
      // composed after this refresh whatever the test says, so the test is judged on the data
      // here, as for an idle query: accepted, the query is driven below; rejected, it owes nothing.
      if (query.state.fetchStatus !== "idle" && !fetchOutComposesAfterNow(queryClient, query)) {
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
  for (const query of accepted) {
    owe(state, query, requestedAt, origin);
    drive(state, queryClient, query.queryHash);
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
  }
}
