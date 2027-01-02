import {
  focusManager,
  hashKey,
  type InfiniteData,
  notifyManager,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { queryScreenState } from "../hooks/useQueriesOnScreen";
import { ApiError } from "./client";
import {
  heldAfterSearchTimeout,
  keepingUnanswered,
  lastReadContext,
  owesAPersonsRead,
} from "./query-client";
import {
  BACKGROUND_BURST,
  backgroundBudget,
  backgroundRead,
  claimedRead,
  promote,
  type ReadContext,
  readContext,
  readingAs,
  type StartBudget,
} from "./read-purpose";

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
 * (`ownQuery`). An ordinary refresh never cancels a request, and it fetches one query at most once a second:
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
 * - any other query is fetched now, or, where the tabs of the browser share a budget of such
 *   starts (`api/background-budget.ts`), once the budget grants it one, or one for each page that
 *   a list holds: until then it keeps the fetch it owes, so a person's own fetch of it starts at
 *   once and pays the debt. A read that a known event names starts before every other read owed,
 *   such as those of an incomplete replay. In each of these two parts, what people write on the
 *   issue (`WORDS`) starts first, then the rest of what the page shows, then what its components
 *   report off the screen; of two alike, the one owed for longer.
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

export const WHOLE_REREAD_INTERVAL_MS = 60_000;

export interface RowNames {
  readonly keys: readonly string[];
  readonly roots: readonly string[];
}

type Reach = RowNames | "whole";

/**
 * Which queries a refresh reaches: every query `queryKey` matches (by prefix unless `exact`),
 * filtered by `matchesKey` before considering any response. With `when`, it reaches only those
 * whose answer it accepts. `when` runs against the query's data at the
 * flush, and against `undefined` for a query that holds none and is not fetching (an error, a
 * query never fetched); the query itself is beside it, for a test on the answer rather than the
 * body, such as a 404 a later event cannot change (`answeredNotFound`). For a query with a fetch
 * out - a first load or a refetch - it runs on the response that lands, not on the data that
 * response replaces, which is then fetched again if `when` accepts it; a body composed after the
 * event is not. With `rows`, on a list that holds rows (`meta.readsRows`), it runs on those rows at
 * once, also while a fetch is out or a whole read is owed. If it accepts them, `rows` are read by
 * name: beside a whole read that is out or owed, else by a fetch of their own. With `discardData`,
 * a query it reaches drops its data and any fetch out before it fetches again, so no answer read
 * before the refresh is shown.
 */
export interface RefreshTarget {
  readonly queryKey: QueryKey;
  readonly exact?: boolean;
  readonly matchesKey?: (key: QueryKey) => boolean;
  readonly when?: RefreshCheck;
  readonly discardData?: true;
  readonly rows?: RowNames;
}

/** A test of one query's answer (`RefreshTarget.when`): its data, the query, and the client the
 *  refresh runs on, which `refreshQueries` always hands it; a test called apart from a refresh may
 *  be handed none. A check may do more than answer: it may wait on that client for another
 *  query's answer, and then ask for a refresh of its own (`refreshQueries`), after the refresh
 *  that called it has ended. */
export type RefreshCheck = (data: unknown, query: Query, client?: QueryClient) => boolean;

interface ReachCheck {
  readonly rows: Reach;
  readonly when: RefreshCheck;
}

interface DeferredCheck {
  readonly checks: readonly ReachCheck[];
  readonly named: boolean;
  readonly requestedAt: number;
}

interface RowsReader {
  readonly read: (rows: RowNames) => Promise<void>;
  out: boolean;
}

const namedFetches = new WeakMap<object, RowNames>();

// Per QueryClient, keyed by query hash: when each query's last fetch began (from the cache's
// `fetch` action), which queries have a fetch of all they hold out (`walks`), the moment each owed
// refresh was asked for, which of those a known event named (`named`) and which a person asked for
// (`asked`, with that read's purpose), the timer that will start a refresh the interval holds back,
// and the checks waiting for the response of a fetch that is out (a first load or a refetch) to
// land. Every entry of a hash leaves when its query is removed, but for `owners`, the refresh
// listeners of each `ownQuery` owner, which their owners remove.
// `unhold` is the subscription to `focusManager` held while the hidden page holds a fetch back,
// and only then, so no client stays subscribed to the page's visibility once it owes nothing.
interface SchedulerState {
  readonly started: Map<string, number>;
  readonly walks: Set<string>;
  readonly settled: Map<string, number>;
  readonly owed: Map<string, number>;
  readonly named: Set<string>;
  readonly asked: Map<string, ReadContext>;
  readonly timers: Map<string, number>;
  readonly deferred: Map<string, DeferredCheck>;
  readonly owners: Map<string, Set<() => void>>;
  readonly begun: Map<string, number>;
  readonly answered: Map<string, number>;
  readonly heals: Map<string, number>;
  readonly lacks: Map<string, Reach>;
  readonly paying: Map<string, Reach>;
  readonly readers: Map<string, RowsReader>;
  readonly wanted: Map<string, RowNames>;
  readonly wholes: Map<string, number>;
  reads: number;
  discardedAt: number | undefined;
  telling: boolean;
  inboxTimer: number | undefined;
  unhold: (() => void) | undefined;
  claiming: boolean;
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

const readWatchers = new WeakMap<QueryClient, Set<() => void>>();

export type ReadAfterDiscard = "answered" | "failed" | "reading";

export function watchReads(queryClient: QueryClient, changed: () => void): () => void {
  const watchers = readWatchers.get(queryClient) ?? new Set<() => void>();
  readWatchers.set(queryClient, watchers);
  const watcher = () => changed();
  watchers.add(watcher);
  return () => {
    watchers.delete(watcher);
  };
}

function tellReadWatchers(state: SchedulerState, queryClient: QueryClient): void {
  if (state.telling) return;
  state.telling = true;
  notifyManager.schedule(() => {
    state.telling = false;
    for (const watcher of [...(readWatchers.get(queryClient) ?? [])]) watcher();
  });
}

export function readAfterDiscard(queryClient: QueryClient, queryKey: QueryKey): ReadAfterDiscard {
  const state = schedulers.get(queryClient);
  const discardedAt = state?.discardedAt;
  if (state === undefined || discardedAt === undefined) return "answered";
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined || (state.answered.get(query.queryHash) ?? 0) <= discardedAt) {
    return "reading";
  }
  if (query.state.status !== "error") return "answered";
  return query.state.fetchStatus === "idle" ? "failed" : "reading";
}

export function askReadAfterDiscard(queryClient: QueryClient, queryKey: QueryKey): void {
  const state = schedulers.get(queryClient);
  const discardedAt = state?.discardedAt;
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (state === undefined || discardedAt === undefined || query === undefined) return;
  const hash = query.queryHash;
  if ((state.answered.get(hash) ?? 0) > discardedAt || state.owed.has(hash)) return;
  if (query.state.fetchStatus !== "idle" && (state.begun.get(hash) ?? 0) > discardedAt) return;
  owe(state, query, Date.now());
  drive(state, queryClient, hash);
}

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
    answered: new Map(),
    asked: new Map(),
    begun: new Map(),
    claiming: false,
    deferred: new Map(),
    discardedAt: undefined,
    inboxTimer: undefined,
    heals: new Map(),
    lacks: new Map(),
    named: new Set(),
    owed: new Map(),
    owners: new Map(),
    paying: new Map(),
    readers: new Map(),
    reads: 0,
    started: new Map(),
    settled: new Map(),
    telling: false,
    timers: new Map(),
    unhold: undefined,
    wanted: new Map(),
    walks: new Set(),
    wholes: new Map(),
  };
  schedulers.set(queryClient, state);
  const cache = queryClient.getQueryCache();
  const onFocus = cache.onFocus.bind(cache);
  const onOnline = cache.onOnline.bind(cache);
  cache.onFocus = () => {
    if (backgroundBudget() === undefined) onFocus();
    else
      oweWhereDue(
        state,
        queryClient,
        (on) => on.shouldFetchOnWindowFocus(),
        (query) => query.onFocus()
      );
  };
  cache.onOnline = () => {
    if (backgroundBudget() === undefined) onOnline();
    else
      oweWhereDue(
        state,
        queryClient,
        (on) => on.shouldFetchOnReconnect(),
        (query) => query.onOnline()
      );
  };
  // One subscription for the client, not one per query, so nothing can be stranded.
  cache.subscribe((change) => {
    const query = change.query;
    const hash = query.queryHash;
    if (change.type === "removed") {
      window.clearTimeout(state.timers.get(hash));
      state.timers.delete(hash);
      state.started.delete(hash);
      state.walks.delete(hash);
      state.settled.delete(hash);
      state.begun.delete(hash);
      state.answered.delete(hash);
      forgive(state, hash);
      state.deferred.delete(hash);
      window.clearTimeout(state.heals.get(hash));
      state.heals.delete(hash);
      state.lacks.delete(hash);
      state.paying.delete(hash);
      state.readers.delete(hash);
      state.wanted.delete(hash);
      state.wholes.delete(hash);
      tellReadWatchers(state, queryClient);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      // A next or previous page's read starts no fetch of the pages the query holds. Where it
      // cancels one, as TanStack's default does, those pages are owed again.
      if (action.meta?.fetchMore === undefined) {
        beginPaying(
          state,
          hash,
          action.meta === undefined ? undefined : namedFetches.get(action.meta)
        );
        state.started.set(hash, Date.now());
        state.walks.add(hash);
        state.reads += 1;
        state.begun.set(hash, state.reads);
        tellReadWatchers(state, queryClient);
      } else if (state.walks.delete(hash)) {
        owe(state, query, state.started.get(hash) ?? Date.now());
      }
      return;
    }
    if (action.type === "invalidate") state.lacks.set(hash, "whole");
    if (action.type === "setState") tellReadWatchers(state, queryClient);
    if (query.state.fetchStatus === "idle") {
      state.walks.delete(hash);
      settlePaying(state, queryClient, query, action.type === "success");
    }
    if (
      query.meta?.refreshAfterSettle === true &&
      (action.type === "error" || (action.type === "success" && action.manual !== true))
    ) {
      state.settled.set(hash, Date.now());
    }
    if (action.type === "error" || (action.type === "success" && action.manual !== true)) {
      const begun = state.begun.get(hash);
      if (begun !== undefined) state.answered.set(hash, begun);
      tellReadWatchers(state, queryClient);
    }
    if (action.type === "error") {
      // A refused refetch must not leave the answer from before the refusal on screen.
      if (
        query.meta?.discardOnAccessRefusal === true &&
        action.error instanceof ApiError &&
        (action.error.status === 403 || action.error.status === 404) &&
        query.state.data !== undefined
      ) {
        query.setState({ data: undefined, dataUpdatedAt: 0 });
      }
      // A first load that failed has no body to judge: the query shows its error and retries on
      // its own terms. A refetch that failed leaves the data it would have replaced on screen,
      // which is judged instead.
      const check = state.deferred.get(hash);
      state.deferred.delete(hash);
      const data = query.state.data;
      if (check !== undefined && data !== undefined) {
        const reaches = acceptedReaches(check.checks, data, query);
        if (reaches.length > 0) {
          owe(state, query, check.requestedAt, reaches);
          // Another listener may take the stale mark for this failure's own and clear it, as the
          // "Referenced by" list does, so the debt stands until `drive` marks the query again.
          state.owed.set(hash, Math.max(state.owed.get(hash) ?? -Infinity, check.requestedAt));
          if (check.named) putFirst(state, hash);
        }
      }
    }
    if (action.type === "success" && action.manual !== true) {
      const check = state.deferred.get(hash);
      if (check !== undefined) {
        state.deferred.delete(hash);
        const started = state.started.get(hash);
        const composedAfter = started !== undefined && started > check.requestedAt;
        if (!composedAfter) {
          const reaches = acceptedReaches(check.checks, query.state.data, query);
          if (reaches.length > 0) {
            owe(state, query, check.requestedAt, reaches);
            if (check.named) putFirst(state, hash);
          }
        }
      }
    }
    // A query that owes a refresh settled: drive it, outside this notification, since the cache
    // is still dispatching the action that settled it.
    if (query.state.fetchStatus === "idle" && state.owed.has(hash) && !state.timers.has(hash)) {
      if (query.meta?.inboxListHalf === true) scheduleInboxRefresh(state, queryClient);
      else driveAfter(state, queryClient, hash, 0);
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

function joinedRows(rows: readonly RowNames[]): RowNames {
  return {
    keys: [...new Set(rows.flatMap(({ keys }) => keys))],
    roots: [...new Set(rows.flatMap(({ roots }) => roots))],
  };
}

function namedRows(reaches: readonly Reach[]): RowNames[] {
  return reaches.filter((reach): reach is RowNames => reach !== "whole");
}

function joinedReach(reaches: readonly Reach[]): Reach {
  const rows = namedRows(reaches);
  return rows.length === reaches.length ? joinedRows(rows) : "whole";
}

function want(state: SchedulerState, hash: string, reaches: readonly Reach[]): void {
  const rows = namedRows(reaches);
  const wanted = state.wanted.get(hash);
  if (rows.length > 0) {
    state.wanted.set(hash, joinedRows(wanted === undefined ? rows : [wanted, ...rows]));
  }
}

function lackAll(state: SchedulerState, hash: string): void {
  state.lacks.set(hash, "whole");
  state.wanted.delete(hash);
}

const holdsRows = (query: Query): boolean =>
  query.meta?.readsRows === true && query.state.data !== undefined;

function acceptedReaches(checks: readonly ReachCheck[], data: unknown, query: Query): Reach[] {
  const accepted: Reach[] = [];
  for (const { rows, when } of checks) {
    if (accepted.includes("whole") && !holdsRows(query)) break;
    if (when(data, query)) accepted.push(rows);
  }
  return accepted;
}

function checksOfShownRows(checks: readonly ReachCheck[], query: Query): ReachCheck[] {
  if (!holdsRows(query)) return [];
  return checks.filter(({ rows, when }) => rows !== "whole" && when(query.state.data, query));
}

function beginPaying(state: SchedulerState, hash: string, named: RowNames | undefined): void {
  state.paying.set(hash, named ?? "whole");
  state.lacks.delete(hash);
  if (named !== undefined) {
    state.wanted.delete(hash);
    return;
  }
  state.wholes.set(hash, Date.now());
  window.clearTimeout(state.heals.get(hash));
  state.heals.delete(hash);
}

function settlePaying(
  state: SchedulerState,
  queryClient: QueryClient,
  query: Query,
  landed: boolean
): void {
  const hash = query.queryHash;
  const paid = state.paying.get(hash);
  if (paid === undefined) return;
  state.paying.delete(hash);
  const lacked = state.lacks.get(hash);
  if (paid !== "whole" || (!landed && holdsRows(query))) healLater(state, queryClient, query);
  if (!landed) {
    state.lacks.set(hash, joinedReach(lacked === undefined ? [paid] : [lacked, paid]));
    want(state, hash, [paid]);
  } else if (paid !== "whole") {
    return;
  } else if (lacked === undefined) {
    state.wanted.delete(hash);
  } else if (lacked !== "whole") {
    state.wanted.set(hash, lacked);
  }
}

function healLater(state: SchedulerState, queryClient: QueryClient, query: Query): void {
  const hash = query.queryHash;
  if (state.heals.has(hash)) return;
  const now = Date.now();
  const due = (state.wholes.get(hash) ?? now) + WHOLE_REREAD_INTERVAL_MS;
  state.heals.set(
    hash,
    window.setTimeout(
      () => {
        state.heals.delete(hash);
        owe(state, query, Date.now());
        drive(state, queryClient, hash);
      },
      Math.min(WHOLE_REREAD_INTERVAL_MS, Math.max(0, due - now))
    )
  );
}

export function namedRowsToRead({ state: { fetchMeta } }: Query): RowNames | undefined {
  return fetchMeta === null ? undefined : namedFetches.get(fetchMeta);
}

export function readNamedBeside(
  queryClient: QueryClient,
  { queryHash: hash }: Query,
  read: (rows: RowNames) => Promise<void>
): () => void {
  const state = schedulers.get(queryClient);
  if (state === undefined) return () => {};
  const reader: RowsReader = { out: false, read };
  state.readers.set(hash, reader);
  driveBeside(state, queryClient, hash);
  return () => {
    if (state.readers.get(hash) === reader) state.readers.delete(hash);
  };
}

function waitsBeside(state: SchedulerState, hash: string): boolean {
  return state.wanted.has(hash) && state.readers.get(hash)?.out === false;
}

function driveBeside(state: SchedulerState, queryClient: QueryClient, hash: string): void {
  if (!waitsBeside(state, hash)) return;
  const budget = backgroundBudget();
  if (budget === undefined) readBeside(state, queryClient, hash, backgroundRead());
  else if (!state.claiming) void startWithin(budget, state, queryClient);
}

function readBeside(
  state: SchedulerState,
  queryClient: QueryClient,
  hash: string,
  context: ReadContext
): void {
  const reader = state.readers.get(hash);
  const rows = state.wanted.get(hash);
  if (reader === undefined || rows === undefined) return;
  const query = queryClient.getQueryCache().get(hash);
  state.wanted.delete(hash);
  reader.out = true;
  const next = Date.now() + MIN_REFETCH_INTERVAL_MS;
  void readingAs(context, () => reader.read(rows))
    .catch(() => {
      const kept = query !== undefined && queryClient.getQueryCache().get(hash) === query;
      if (!kept || !holdsRows(query)) return;
      want(state, hash, [rows]);
      driveBeside(state, queryClient, hash);
    })
    .then(() => {
      window.setTimeout(
        () => {
          reader.out = false;
          driveBeside(state, queryClient, hash);
        },
        Math.max(0, next - Date.now())
      );
    });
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
 * and come at most once a second. The catch-up of the steps read is that owner
 * (`features/steps/steps-catch-up.ts`), for the Steps tab, the history in Details and the Plan
 * view.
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
  const listener = () => readingAs(backgroundRead(), onRefresh);
  owners.add(listener);
  return {
    read: () => {
      const requestedAt = Date.now();
      state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
      const context = readContext(queryClient.getQueryData(queryKey) === undefined);
      if (context.purpose !== "background") {
        state.asked.set(hash, context);
        const query = queryClient.getQueryCache().get(hash);
        if (query !== undefined && query.state.fetchStatus !== "idle") {
          promote(lastReadContext(query));
        }
      }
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
function owe(
  state: SchedulerState,
  query: Query,
  requestedAt: number,
  reaches: readonly Reach[] = ["whole"]
): void {
  const hash = query.queryHash;
  const lacked =
    state.lacks.get(hash) ??
    (query.state.isInvalidated && !state.paying.has(hash) ? "whole" : undefined);
  const inactive = !query.isActive() && query.state.fetchStatus === "idle";
  if (
    inactive &&
    query.meta?.retryOnEventAfterError === true &&
    query.state.status === "error" &&
    query.state.data === undefined
  ) {
    query.setState({ error: null, status: "pending" });
  }
  query.invalidate();
  if (query.isStatic() || heldAfterSearchTimeout(query) || inactive) {
    lackAll(state, hash);
    return;
  }
  state.lacks.set(hash, joinedReach(lacked === undefined ? reaches : [lacked, ...reaches]));
  want(state, hash, reaches);
  state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
}

/** Whether this debt still needs a fetch and no request or timer is driving it. */
function canRefresh(state: SchedulerState, query: Query): boolean {
  const { queryHash: hash } = query;
  const requestedAt = state.owed.get(hash);
  if (requestedAt === undefined) return false;
  const started = state.started.get(hash);
  if (started !== undefined && started > requestedAt) {
    // A fetch begun after the request already answers it, whoever started it.
    forgive(state, hash);
    return false;
  }
  if (query.state.fetchStatus !== "idle" || state.timers.has(hash)) {
    // In flight: the cache subscription drives it again when it settles. Or already scheduled.
    return false;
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
    lackAll(state, hash);
    return false;
  }
  return true;
}

/** Starts the fetch a query owes, now or once the in-flight, interval and hidden-page rules allow
 *  it. */
function drive(state: SchedulerState, queryClient: QueryClient, hash: string): void {
  const query = queryClient.getQueryCache().get(hash);
  if (query === undefined || !canRefresh(state, query)) return;
  if (!focusManager.isFocused()) {
    // The page is hidden: the query keeps its debt, and the page shown again fetches it.
    holdUntilShown(state, queryClient);
    return;
  }
  if (query.meta?.inboxListHalf === true) {
    scheduleInboxRefresh(state, queryClient);
    return;
  }
  const wait = untilInterval(state, [hash]);
  if (wait > 0) driveAfter(state, queryClient, hash, wait);
  else start(state, queryClient, [query]);
}

function untilInterval(state: SchedulerState, hashes: readonly string[]): number {
  const lastRead = Math.max(
    ...hashes.flatMap((hash) => [
      state.started.get(hash) ?? -Infinity,
      state.settled.get(hash) ?? -Infinity,
    ])
  );
  // Clamped to the interval, so a wall clock stepped backwards never holds a refresh longer.
  return Math.min(
    MIN_REFETCH_INTERVAL_MS,
    Math.max(0, lastRead + MIN_REFETCH_INTERVAL_MS - Date.now())
  );
}

function start(state: SchedulerState, queryClient: QueryClient, queries: readonly Query[]): void {
  const budget = backgroundBudget();
  for (const query of queries) {
    const aPersonWaits = state.asked.has(query.queryHash) || owesAPersonsRead(query);
    if (budget === undefined || aPersonWaits) fetchOwed(state, query);
  }
  if (budget !== undefined && !state.claiming) void startWithin(budget, state, queryClient);
}

function fetchOwed(
  state: SchedulerState,
  query: Query,
  context: ReadContext = state.asked.get(query.queryHash) ?? backgroundRead()
): void {
  const lacked = state.lacks.get(query.queryHash) ?? "whole";
  forgive(state, query.queryHash);
  const meta = {};
  if (lacked !== "whole" && holdsRows(query)) {
    namedFetches.set(meta, lacked);
  }
  readingAs(context, () => {
    void query.fetch(undefined, { cancelRefetch: false, meta }).catch(() => undefined);
  });
}

async function startWithin(
  budget: StartBudget,
  state: SchedulerState,
  queryClient: QueryClient
): Promise<void> {
  state.claiming = true;
  try {
    const beside = () => [...state.wanted.keys()].filter((hash) => waitsBeside(state, hash));
    while (beside().length > 0 || readyRequests(state, queryClient).length > 0) {
      let granted = await budget.claim(() => [
        ...beside().map(() => 1),
        ...readyRequests(state, queryClient).map(startsOf),
      ]);
      for (const hash of beside().slice(0, granted)) {
        granted -= 1;
        readBeside(state, queryClient, hash, claimedRead(1));
      }
      for (const queries of readyRequests(state, queryClient)) {
        const left = startsOf(queries);
        if (left > granted) break;
        granted -= left;
        const context = claimedRead(left);
        for (const query of queries) fetchOwed(state, query, context);
      }
    }
  } finally {
    state.claiming = false;
  }
}

const WORDS: ReadonlySet<string> = new Set(["asks", "comments", "conversation-tree"]);

function startsOf(queries: readonly Query[]): number {
  const [query, ...others] = queries;
  if (query === undefined || others.length > 0) return 1;
  const held: Partial<InfiniteData<unknown>> | undefined = query.state.data ?? undefined;
  const pages =
    Array.isArray(held?.pages) && Array.isArray(held.pageParams) ? held.pages.length : 1;
  const beside = typeof query.meta?.readsBeside === "number" ? query.meta.readsBeside : 0;
  return Math.min(Math.max(1, pages) + beside, BACKGROUND_BURST);
}

function readyRequests(state: SchedulerState, queryClient: QueryClient): Query[][] {
  const requests = new Map<string, Query[]>();
  for (const hash of [...state.owed.keys()]) {
    const query = queryClient.getQueryCache().get(hash);
    if (query === undefined || !canRefresh(state, query)) continue;
    const inboxHalf = query.meta?.inboxListHalf === true;
    if (inboxHalf && state.inboxTimer !== undefined) continue;
    const wait = untilInterval(state, [hash]);
    if (wait > 0) {
      if (inboxHalf) scheduleInboxRefresh(state, queryClient, wait);
      else driveAfter(state, queryClient, hash, wait);
      continue;
    }
    const request = inboxHalf ? "inbox" : query.meta?.readsTogether === true ? "together" : hash;
    const queries = requests.get(request);
    if (queries === undefined) requests.set(request, [query]);
    else queries.push(query);
  }
  const rank = (queries: readonly Query[]) => {
    const part = queries.some((query) => state.named.has(query.queryHash)) ? 0 : 3;
    const shown = queries.filter(
      (query) => queryScreenState(queryClient, query.queryHash) !== "off"
    );
    if (shown.length === 0) return part + 2;
    return part + (shown.some((query) => WORDS.has(String(query.queryKey[0]))) ? 0 : 1);
  };
  return [...requests.values()].sort((first, second) => rank(first) - rank(second));
}

function oweWhereDue(
  state: SchedulerState,
  queryClient: QueryClient,
  due: (observer: Query["observers"][number]) => boolean,
  goOn: (query: Query) => void
): void {
  const now = Date.now();
  notifyManager.batch(() => {
    for (const query of queryClient.getQueryCache().getAll()) {
      const out = state.paying.get(query.queryHash);
      const joinsWhole =
        query.state.fetchStatus !== "idle" && (out === undefined || out === "whole");
      if (joinsWhole || !query.observers.some(due)) {
        readingAs(backgroundRead(), () => goOn(query));
        continue;
      }
      owe(state, query, now);
      drive(state, queryClient, query.queryHash);
    }
  });
}

/** Inbox asks and threads share one HTTP read when their queries start together. Collect the
 *  debts on the next turn, after the event batch or focus listeners have marked them all. */
function scheduleInboxRefresh(state: SchedulerState, queryClient: QueryClient, delay = 0): void {
  if (state.inboxTimer !== undefined) return;
  state.inboxTimer = window.setTimeout(() => {
    state.inboxTimer = undefined;
    if (!focusManager.isFocused()) {
      if (state.owed.size !== 0) holdUntilShown(state, queryClient);
      return;
    }
    const cache = queryClient.getQueryCache();
    const ready: Query[] = [];
    for (const hash of state.owed.keys()) {
      const query = cache.get(hash);
      if (query?.meta?.inboxListHalf === true && canRefresh(state, query)) ready.push(query);
    }
    const wait = untilInterval(
      state,
      ready.map((query) => query.queryHash)
    );
    if (wait > 0) {
      scheduleInboxRefresh(state, queryClient, wait);
      return;
    }
    start(state, queryClient, ready);
  }, delay);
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
  state.named.delete(hash);
  state.asked.delete(hash);
  if (state.owed.size === 0 && state.unhold !== undefined) {
    state.unhold();
    state.unhold = undefined;
  }
}

function putFirst(state: SchedulerState, hash: string): void {
  if (state.owed.has(hash)) state.named.add(hash);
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

export function refreshOnFocus(queryClient: QueryClient, queryKey: QueryKey, delay: number): void {
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined || !query.isActive() || query.state.fetchStatus !== "idle") return;
  const { staleTime } = queryClient.defaultQueryOptions({ queryKey });
  const maxAge = typeof staleTime === "function" ? staleTime(query) : staleTime;
  if (query.state.status !== "error" && !query.isStaleByTime(maxAge)) return;
  const state = schedulerFor(queryClient);
  const hash = query.queryHash;
  if (state.owed.has(hash)) return;
  owe(state, query, Date.now());
  if (state.owed.has(hash)) driveAfter(state, queryClient, hash, delay);
}

interface Reached {
  readonly checks: ReachCheck[];
  readonly reaches: Reach[];
}

function queriesReached(
  queryClient: QueryClient,
  targets: readonly RefreshTarget[] | undefined,
  discard: Set<Query>
): Map<Query, Reached> {
  const cache = queryClient.getQueryCache();
  const reached = new Map<Query, Reached>();
  if (targets === undefined) {
    for (const query of cache.getAll()) {
      // No Dispatch event changes GitHub's answer. Explicit refreshes, window focus and each
      // GitHub query's own interval while the page is shown read it, rather than every incomplete
      // replay.
      if (isGitHubQuery(query)) {
        continue;
      }
      if (isSourceBindingQuery(query)) {
        continue;
      }
      reached.set(query, { checks: [], reaches: ["whole"] });
    }
  } else {
    for (const target of targets) {
      // Each check is handed this client, whenever it runs: at once below, or on the response of
      // a fetch out, which the cache's subscription judges it by.
      const { rows = "whole", when } = target;
      for (const query of cache.findAll({ exact: target.exact, queryKey: target.queryKey })) {
        if (target.matchesKey?.(query.queryKey) === false) {
          continue;
        }
        if (target.discardData === true) discard.add(query);
        const current = reached.get(query) ?? { checks: [], reaches: [] };
        reached.set(query, current);
        if (when === undefined) {
          current.reaches.push(rows);
        } else {
          current.checks.push({ rows, when: (data, judged) => when(data, judged, queryClient) });
        }
      }
    }
  }
  return reached;
}

export function refreshQueries(
  queryClient: QueryClient,
  targets?: readonly RefreshTarget[],
  named: readonly RefreshTarget[] = []
): void {
  const state = schedulerFor(queryClient);
  const requestedAt = Date.now();
  if (targets?.some(({ discardData }) => discardData === true) === true) {
    state.discardedAt = state.reads;
    tellReadWatchers(state, queryClient);
  }
  const discard = new Set<Query>();
  const judged = (
    from: readonly RefreshTarget[] | undefined,
    byEvent: boolean
  ): Map<Query, readonly Reach[]> => {
    const due = new Map<Query, readonly Reach[]>();
    for (const [query, { checks, reaches }] of queriesReached(queryClient, from, discard)) {
      if (isLiveQuery(query)) {
        continue;
      }
      const readWhole = reaches.includes("whole");
      if (query.state.fetchStatus === "idle") {
        if (!readWhole || holdsRows(query)) {
          reaches.push(...acceptedReaches(checks, query.state.data, query));
        }
      } else {
        const shown = checksOfShownRows(checks, query);
        reaches.push(...shown.map(({ rows }) => rows));
        const waiting = checks.filter((check) => !shown.includes(check));
        // A fetch is out: its response replaces the data here, so the test waits for it, unless the
        // query is owed a fetch anyway. A list of rows also reads the accepted ones by name.
        if (waiting.length > 0 && (!readWhole || query.meta?.readsRows === true)) {
          const pending = state.deferred.get(query.queryHash);
          state.deferred.set(query.queryHash, {
            checks: [...(pending?.checks ?? []), ...waiting],
            named: byEvent || pending?.named === true,
            requestedAt: Math.max(pending?.requestedAt ?? requestedAt, requestedAt),
          });
        }
      }
      if (reaches.length > 0) due.set(query, reaches);
    }
    return due;
  };
  // Judge all checks ready now before any mark or fetch, so this refresh's marks decide none.
  // With a fetch out, a check that no shown row meets is judged on its answer, after these marks.
  const ofEvents = judged(named, true);
  const ofOthers = judged(targets, false);
  const accepted = [...new Set([...ofEvents.keys(), ...ofOthers.keys()])];
  // A refresh's reads may be sent a few at a time, in the order it owes them: what the reader sees
  // goes first. The sort is stable, so each part keeps its order.
  accepted.sort(
    (first, second) =>
      Number(queryScreenState(queryClient, second.queryHash) === "on") -
      Number(queryScreenState(queryClient, first.queryHash) === "on")
  );
  // Every drop comes before the first read: one query's read may send another's, and a later drop
  // would cancel it. A drop cancels each fetch begun before it, so a fetch begun in its own
  // millisecond pays what the query owes: the two times below keep the two apart.
  const dropped = requestedAt - 1;
  for (const query of accepted) {
    if (!discard.has(query)) continue;
    state.deferred.delete(query.queryHash);
    state.wanted.delete(query.queryHash);
    const started = state.started.get(query.queryHash);
    if (started !== undefined) state.started.set(query.queryHash, Math.min(started, dropped));
    const dataUpdateCount = Math.max(query.state.dataUpdateCount, Number(query.isFetched()));
    void query.cancel({ silent: true });
    // Keep isFetched true for settled reads so a loaded view can still draw its other reads.
    keepingUnanswered(query, () =>
      query.setState({
        ...query.resetState,
        data: undefined,
        dataUpdateCount,
        dataUpdatedAt: 0,
        status: "pending",
      })
    );
  }
  for (const query of accepted) {
    owe(state, query, discard.has(query) ? dropped : requestedAt, [
      ...(ofEvents.get(query) ?? []),
      ...(ofOthers.get(query) ?? []),
    ]);
    drive(state, queryClient, query.queryHash);
    driveBeside(state, queryClient, query.queryHash);
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
    if (ofEvents.has(query)) putFirst(state, query.queryHash);
  }
}
