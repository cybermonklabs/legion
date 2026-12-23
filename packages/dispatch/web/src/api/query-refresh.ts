import {
  focusManager,
  hashKey,
  isCancelledError,
  matchQuery,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { queryScreenState } from "../features/shell/useQueriesOnScreen";
import { ApiError, isNoRoute, isNotOfferedYet, isRetryableQueryError } from "./client";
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
 *   a read whose query opts into `refreshAfterSettle` keeps the interval after it settles instead;
 * - while the page is hidden (TanStack's `focusManager`, which reads `visibilitychange`), no
 *   query is fetched here and no timer is held: each keeps the fetch it owes, and the page shown
 *   again fetches each such query once, under these same rules. This holds for every fetch this
 *   scheduler starts, an owner's read among them;
 * - any other query is fetched now.
 *
 * When a fetch takes longer than the interval, the in-flight rule wins: the next fetch starts when
 * it settles. A refresh is owed from the moment it is asked for - one of the feed's batch, from the
 * arrival of the last event of it that reaches the query (`hearRefresh`) - and any fetch that
 * begins later - one this scheduler starts, a mount's, a mutation's, a reader's own - pays it once
 * its answer lands, and not before: such a fetch reads what was committed after the event, so its
 * answer settles the debt, whatever timer the interval holds, and one that fails or is cancelled
 * pays nothing, so the query is fetched again under these rules. Where a fetch this scheduler
 * started fails, the debt stays for one more fetch, at the interval, only where that fetch made
 * one try and brought no answer, of a query something renders (`owesAnotherRead`): an answer the
 * app treats as final, a record's 404 among them, pays it; a read whose own retries ran, or an
 * owner's read, keeps its own rule; and a read no build that answered offers yet takes none, since
 * a read during the release's roll reaches an older build as likely as not. Where the one more
 * fetch fails too, the debt is dropped rather than fetched on every second, and a later event,
 * which raises the debt, starts that count over. TanStack marks a failed fetch stale, so the next
 * mount, focus or reader fetches a query whose debt was dropped. A read of an infinite query's
 * next or previous page pays nothing either, even where it cancels a fetch of the pages held
 * (`fetchNextPage`, TanStack's `fetchMore`). That read does not refresh pages already held. A new
 * comment thread can precede the cursor while the Conversation walks its pages
 * (`features/conversation/conversation-comments.ts`), so only a fetch from the first page can read
 * it. The live-owned queries (`meta.live`, `api/live-socket.ts`) are never touched: their
 * subscription keeps them current.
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
  /** The turn the refresh was asked at (`SchedulerState.turn`). */
  readonly since: number;
  readonly when: readonly RefreshCheck[];
}

/** A target of the events the feed has heard in the batch it has not yet handed over
 *  (`hearRefresh`), kept once for each filter: the turn of the last arrival that named it with no
 *  test of the data, and of the last that named it at all. */
interface HeardTarget {
  readonly filter: { readonly exact?: boolean; readonly queryKey: QueryKey };
  heard?: number;
  arrived: number;
}

/** The order of one query's fetches in turns (`fetchOrder`): the turn its last fetch of any kind
 *  began at, the turn of the fetch whose answer it last took, and the turn of the last fetch
 *  refused, a cancelled one aside; 0 where there was none. A write by hand answers no fetch, so it
 *  leaves `answered` as it was. */
export interface FetchOrder {
  started: number;
  answered: number;
  refused: number;
}

/**
 * What the scheduler holds of one query, by its hash; the record leaves when the query is removed.
 * A turn is one step of `SchedulerState.turn`, taken at each moment a record dates, so turns order
 * those moments exactly, as two moments in one millisecond of the clock are not: an answer read by
 * a fetch begun at a later turn than a debt's pays it.
 */
interface QueryRecord {
  /** When the query's last fetch began (the cache's `fetch` action), by the clock, for the
   *  interval. */
  started?: number;
  /** When the query's last fetch settled, by the clock, for the interval of a query that keeps it
   *  after it settles (`meta.refreshAfterSettle`). */
  settled?: number;
  /** The turn the query's last fetch began at. */
  begun?: number;
  /** The turn the fetch its answer came from began at. */
  answered?: number;
  /** The turn the last fetch `drive` started began at. */
  driven?: number;
  /** The turn of the owed refresh (`SchedulerState.owed`) that one such fetch begun after it has
   *  failed to pay, which a second such failure drops. */
  failed?: number;
  /** The timer that will start a refresh the interval holds back. */
  timer?: number;
  /** Whether the query waits to be fetched beside the Inbox's other half (`driveInboxTogether`),
   *  which no other drive of it starts before. */
  focusPending?: boolean;
  /** The checks waiting for the response of a fetch that is out (a first load or a refetch) to
   *  land. */
  deferred?: DeferredCheck;
  /** The turn the cache took the query at, where the scheduler saw it come: an event heard at
   *  that turn or before it came before the query, and reached nothing of it (`heardTurns`). */
  created?: number;
  order?: FetchOrder;
}

// Per QueryClient: the record of each query, by its hash; `owed`, the turn each owed refresh was
// asked at - or its event was heard at -, by hash, in the order each debt was raised, which the
// page shown again drives them in; `heard`, the targets of the events the feed has heard in the
// batch it has not yet handed over, by filter (`hearRefresh`); `owners`, the refresh listeners of
// each `ownQuery` owner, which their owners remove, so they outlive a removed query; and
// `hearers`, the readers of each query's heard debt, by its hash (`subscribeHeardRefreshes`),
// which their readers remove. `unhold` is the subscription to `focusManager` held while the hidden
// page holds a fetch back, and only then, so no client stays subscribed to the page's visibility
// once it owes nothing.
interface SchedulerState {
  readonly queries: Map<string, QueryRecord>;
  readonly owed: Map<string, number>;
  readonly heard: Map<string, HeardTarget>;
  readonly hearers: Map<string, Set<() => void>>;
  readonly owners: Map<string, Set<() => void>>;
  turn: number;
  unhold: (() => void) | undefined;
}

/** The next turn of `state`, for a moment the scheduler orders. */
function nextTurn(state: SchedulerState): number {
  state.turn += 1;
  return state.turn;
}

/** The record of the query `hash`, made empty where it has none. */
function recordOf(state: SchedulerState, hash: string): QueryRecord {
  let record = state.queries.get(hash);
  if (record === undefined) {
    record = {};
    state.queries.set(hash, record);
  }
  return record;
}

/** The turns of the arrivals the feed has heard in its batch that reach `query` (`hearRefresh`):
 *  of the last whose target has no test of the data, and of the last of any. An arrival at or
 *  before the turn the cache took the query at came before it, and none reaches a query whose
 *  refresh owes nothing: a live one, a static one or a search held after its timeout. */
function heardTurns(
  state: SchedulerState,
  query: Query
): { arrived: number | undefined; heard: number | undefined } {
  let arrived: number | undefined;
  let heard: number | undefined;
  if (
    state.heard.size === 0 ||
    isLiveQuery(query) ||
    query.isStatic() ||
    heldAfterSearchTimeout(query)
  ) {
    return { arrived, heard };
  }
  const created = state.queries.get(query.queryHash)?.created ?? 0;
  for (const target of state.heard.values()) {
    if (target.arrived <= created || !matchQuery(target.filter, query)) continue;
    arrived = Math.max(arrived ?? 0, target.arrived);
    if (target.heard !== undefined && target.heard > created) {
      heard = Math.max(heard ?? 0, target.heard);
    }
  }
  return { arrived, heard };
}

/** Whether the query `hash` names owes the debt of an event the feed has heard (`hearRefresh`):
 *  the event still waits for its batch, and the query took its answer from no fetch begun after
 *  that event's arrival. */
function heardDebt(state: SchedulerState, queryClient: QueryClient, hash: string): boolean {
  const query = queryClient.getQueryCache().get(hash);
  if (query === undefined) return false;
  const { heard } = heardTurns(state, query);
  return heard !== undefined && !((state.queries.get(hash)?.answered ?? 0) > heard);
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

/** Whether an event's refresh of `query` is still owed (`owe`) or waits on the fetch it has out
 *  (a deferred check): its data may then be older than an event already asked for, though no
 *  stale mark says so, since a fetch begun before the event clears that mark when it lands. A
 *  debt holds while a fetch begun after it is out, this scheduler's own among them, until that
 *  fetch's answer lands. It also holds while an event the feed has received names the query, which
 *  the cache held as the event came, and its batch has not yet handed the refresh over
 *  (`hearRefresh`), until an answer read by a fetch begun after that event's arrival lands: an
 *  answer read before it, whenever it lands, is older than the event. */
export function owesRefresh(queryClient: QueryClient, query: Pick<Query, "queryHash">): boolean {
  const state = schedulers.get(queryClient);
  if (state === undefined) return false;
  const hash = query.queryHash;
  return (
    state.owed.has(hash) ||
    state.queries.get(hash)?.deferred !== undefined ||
    heardDebt(state, queryClient, hash)
  );
}

/**
 * Records, as an event arrives, the debt its batched refresh will hand the scheduler
 * (`refreshQueries` with `heard`, at the feed's batch window): each query `targets` reaches that
 * the refresh will mark stale, those nothing renders among them, which the refresh marks without a
 * fetch, dated at the event's arrival, so an answer read by a fetch begun after it pays it. Only
 * `owesRefresh` reads that debt, and the readers of a query's debt are told as it changes
 * (`subscribeHeardRefreshes`). It fetches nothing, marks nothing stale and drives nothing, so the
 * refresh's reads and their timing stay the batch's. A target with `when` owes no debt yet, since
 * whether it owes is the flush's check of the data it then holds, which the arrival cannot read;
 * its arrival still dates the batch's refresh of a query a target with no test also reached. It
 * walks no query of the cache: it keeps the targets, and a query's debt is read from them as it is
 * asked for (`heardTurns`), since a replay hands the feed many events at once and the batch's
 * refresh walks the cache once for them all.
 */
export function hearRefresh(queryClient: QueryClient, targets: readonly RefreshTarget[]): void {
  if (targets.length === 0) return;
  const state = schedulerFor(queryClient);
  const owedBefore = new Set(
    [...state.hearers.keys()].filter((hash) => heardDebt(state, queryClient, hash))
  );
  const at = nextTurn(state);
  for (const { exact, queryKey, when } of targets) {
    const filter = `${exact === true} ${hashKey(queryKey)}`;
    const target: HeardTarget = state.heard.get(filter) ?? {
      arrived: at,
      filter: { exact, queryKey },
    };
    target.arrived = at;
    if (when === undefined) target.heard = at;
    state.heard.set(filter, target);
  }
  for (const [hash, readers] of [...state.hearers]) {
    if (owedBefore.has(hash) || !heardDebt(state, queryClient, hash)) continue;
    for (const reader of [...readers]) reader();
  }
}

/** Drops every debt `hearRefresh` recorded, and the dates of its batch, telling the readers of
 *  each query that owed one: the feed calls it once its batch has handed the refresh to the
 *  scheduler, whose own marks hold the debt from then on, and as it stops. */
export function settleHeardRefreshes(queryClient: QueryClient): void {
  const state = schedulers.get(queryClient);
  if (state === undefined || state.heard.size === 0) return;
  const owed = [...state.hearers].filter(([hash]) => heardDebt(state, queryClient, hash));
  state.heard.clear();
  for (const [, readers] of owed) {
    for (const reader of [...readers]) reader();
  }
}

/** Calls `listener` each time the debt `hearRefresh` records on the query `queryHash` names
 *  changes, until the returned stop: an arrival records one, or the batch hands it over. It marks
 *  nothing on the query, so the cache tells nobody of it. */
export function subscribeHeardRefreshes(
  queryClient: QueryClient,
  queryHash: string,
  listener: () => void
): () => void {
  const { hearers } = schedulerFor(queryClient);
  const readers = hearers.get(queryHash) ?? new Set<() => void>();
  hearers.set(queryHash, readers);
  readers.add(listener);
  return () => {
    readers.delete(listener);
    if (readers.size === 0 && hearers.get(queryHash) === readers) hearers.delete(queryHash);
  };
}

/** How many refreshes this scheduler owes and no answer has paid yet (`owe`): each held back by
 *  the one-a-second rule or by a hidden page, or waiting on a fetch of it still out, whose answer
 *  pays it as it lands. The test build's activity reading counts them (`api/query-activity.ts`):
 *  each starts or awaits a read with no further event. */
export function owedRefreshes(queryClient: QueryClient): number {
  return schedulers.get(queryClient)?.owed.size ?? 0;
}

function schedulerFor(queryClient: QueryClient): SchedulerState {
  const existing = schedulers.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const state: SchedulerState = {
    heard: new Map(),
    hearers: new Map(),
    owed: new Map(),
    owners: new Map(),
    queries: new Map(),
    turn: 0,
    unhold: undefined,
  };
  schedulers.set(queryClient, state);
  const cache = queryClient.getQueryCache();
  // A fetch already out began before the clock: it is dated now, before every fetch the clock
  // sees begin, so `fetchOrder` orders its answer too.
  for (const query of cache.getAll()) {
    if (query.state.fetchStatus !== "idle") {
      recordOf(state, query.queryHash).order = {
        answered: 0,
        refused: 0,
        started: nextTurn(state),
      };
    }
  }
  // One subscription for the client, not one per query, so nothing can be stranded.
  cache.subscribe((change) => {
    const query = change.query;
    const hash = query.queryHash;
    if (change.type === "added") {
      recordOf(state, hash).created = state.turn;
      return;
    }
    if (change.type === "removed") {
      window.clearTimeout(state.queries.get(hash)?.timer);
      state.queries.delete(hash);
      forgive(state, hash);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      const record = recordOf(state, hash);
      const turn = nextTurn(state);
      record.order ??= { answered: 0, refused: 0, started: 0 };
      record.order.started = turn;
      if (action.meta?.fetchMore === undefined) {
        record.started = Date.now();
        record.begun = turn;
      } else {
        // A next or previous page's read starts no fetch of the pages the query holds, though it
        // can cancel one, so its answer pays nothing.
        record.begun = undefined;
      }
      return;
    }
    const record = state.queries.get(hash);
    if (
      record !== undefined &&
      query.meta?.refreshAfterSettle === true &&
      (action.type === "error" || (action.type === "success" && action.manual !== true))
    ) {
      record.settled = Date.now();
    }
    if (action.type === "error") {
      if (record?.order !== undefined && !isCancelledError(action.error)) {
        record.order.refused = record.order.started;
      }
      // A first load that failed has no body to judge: the query shows its error and retries on
      // its own terms. A refetch that failed leaves the data it would have replaced on screen,
      // which is judged instead.
      const check = record?.deferred;
      if (record !== undefined) record.deferred = undefined;
      const data = query.state.data;
      if (data !== undefined && check?.when.some((when) => when(data, query)) === true) {
        owe(state, query, check.since);
      }
      const driven = record?.driven;
      const since = state.owed.get(hash);
      if (
        record !== undefined &&
        driven !== undefined &&
        driven === record.begun &&
        since !== undefined &&
        driven > since
      ) {
        // This scheduler's fetch, begun after the debt, failed: it is fetched once more where it
        // owes another read, but not on every second while the failure lasts. TanStack has marked
        // the query stale, so the next mount, focus or reader still fetches it once the debt is
        // dropped.
        if (record.failed !== since && owesAnotherRead(query)) {
          record.failed = since;
        } else {
          forgive(state, hash);
        }
      }
    }
    if (action.type === "success" && action.manual === true && record !== undefined) {
      // Written in place: no fetch read the answer it now holds.
      record.answered = undefined;
    }
    if (action.type === "success" && action.manual !== true && record !== undefined) {
      if (record.order !== undefined) record.order.answered = record.order.started;
      const begun = record.begun;
      if (begun !== undefined) {
        record.answered = begun;
        // A fetch begun after the refresh was asked, or after the event it was asked for was
        // heard, read what came after it: its answer pays the refresh as it lands, though a
        // timer the interval holds back would only find it paid when it fires.
        if ((state.owed.get(hash) ?? begun) < begun) forgive(state, hash);
      }
      const check = record.deferred;
      if (check !== undefined) {
        record.deferred = undefined;
        const composedAfter = begun !== undefined && begun > check.since;
        if (!composedAfter && check.when.some((when) => when(query.state.data, query))) {
          owe(state, query, check.since);
        }
      }
    }
    // A query that owes a refresh settled: drive it, outside this notification, since the cache
    // is still dispatching the action that settled it.
    if (
      query.state.fetchStatus === "idle" &&
      state.owed.has(hash) &&
      record?.timer === undefined &&
      record?.focusPending !== true
    ) {
      driveAfter(state, queryClient, hash, 0);
    }
  });
  return state;
}

/**
 * Starts the scheduler's clock, once for each client: from then on it records when each query's
 * fetches begin, so the first refresh after a page's own loads already keeps the interval, and it
 * dates a fetch already out at once. `useEventFeed` calls it once it subscribes; `refreshQueries`
 * starts it too, for any caller that has not.
 */
export function trackQueryFetches(queryClient: QueryClient): void {
  schedulerFor(queryClient);
}

/** The order of a query whose fetches the clock has dated none of. */
const NO_FETCH: Readonly<FetchOrder> = { answered: 0, refused: 0, started: 0 };

/**
 * The order of the fetches of the query `queryKey` names exactly, on the scheduler's clock:
 * `NO_FETCH` for one the clock has dated no fetch of, every query of a client whose clock has not
 * started (`trackQueryFetches`) among them. It writes nothing, so a render may read it. The order
 * is the query's, not its data's: structural sharing can keep an answer's identity, and a
 * correction can replace it without answering any fetch.
 */
export function fetchOrder(queryClient: QueryClient, queryKey: QueryKey): Readonly<FetchOrder> {
  const query = queryClient.getQueryCache().find({ exact: true, queryKey });
  if (query === undefined) return NO_FETCH;
  return schedulers.get(queryClient)?.queries.get(query.queryHash)?.order ?? NO_FETCH;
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
      const since = nextTurn(state);
      state.owed.set(hash, Math.max(state.owed.get(hash) ?? since, since));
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
 *  owes a fetch begun after the turn `since`. A fetch out settles by clearing the stale mark, so
 *  the debt is what keeps the query stale when nothing renders it once that fetch lands (`drive`).
 *  A static query and a search held after its timeout (`heldAfterSearchTimeout`) owe nothing. */
function owe(state: SchedulerState, query: Query, since: number): void {
  query.invalidate();
  if (
    query.isStatic() ||
    heldAfterSearchTimeout(query) ||
    (!query.isActive() && query.state.fetchStatus === "idle")
  ) {
    return;
  }
  const hash = query.queryHash;
  state.owed.set(hash, Math.max(state.owed.get(hash) ?? since, since));
}

/**
 * Whether a fetch this scheduler started of `query`, which has just failed, leaves a debt that only
 * this scheduler will read: the one more read exists so that a debt is not lost where a read
 * brought no answer. It is decided by what the failed read did, not by the `retry` the query holds
 * as it fails, which is whichever observer rendered last, and which a reference's read wraps in a
 * function whatever it asks (`referenceRetry` in `features/refs/reference-target.ts`). So it holds
 * where all of these do:
 * - the read made one try: TanStack counts each failed try of a fetch (`fetchFailureCount`, from 0
 *   as each fetch starts), so a read whose retries ran - the app's (`queryRetry`), TanStack's
 *   default, or a query's own - has had them, and gets no read on top of them;
 * - its failure can pass (`isRetryableQueryError`): an outcome no read retries is final;
 * - it is no record's 404, which only the event that creates the record changes
 *   (`answeredNotFound`). A build that serves no route for the read (`isNoRoute`) said nothing of
 *   the record, and the one more read may reach one that does;
 * - it is not the client's refusal once its own tries of a route no build that answered offers
 *   are spent (`isNotOfferedYet`). That says nothing of the record either, but takes no read more:
 *   while the release rolls out, a read again reaches an older build as likely as not, as the
 *   client's own rule and the page reads' (`pageRetry`) say. The query stays marked stale for its
 *   next reader;
 * - something renders the query: `drive` reads one nothing renders only for its owner
 *   (`ownQuery`), whose debt is its own read and not an event's refresh, and who asks again on its
 *   own terms.
 */
function owesAnotherRead(query: Query): boolean {
  const { error, fetchFailureCount } = query.state;
  return (
    query.isActive() &&
    fetchFailureCount === 1 &&
    isRetryableQueryError(error) &&
    !isNotOfferedYet(error) &&
    (!answeredNotFound(query) || isNoRoute(error))
  );
}

/** Starts the fetch a query owes, now or once the in-flight, interval and hidden-page rules allow
 *  it. The debt stays while that fetch is out, as for a fetch anyone else begins, and its answer
 *  pays it as it lands (the cache subscription): a reader still sees the answer held as owed until
 *  then. */
function drive(state: SchedulerState, queryClient: QueryClient, hash: string): void {
  const since = state.owed.get(hash);
  const query = queryClient.getQueryCache().get(hash);
  if (since === undefined || query === undefined) {
    return;
  }
  const record = state.queries.get(hash);
  const answered = record?.answered;
  if (answered !== undefined && answered > since) {
    // An answer read by a fetch begun after the request has landed: it answers it, whoever started
    // that fetch. One still out pays nothing until it lands, since it can still fail or be
    // cancelled.
    forgive(state, hash);
    return;
  }
  if (
    query.state.fetchStatus !== "idle" ||
    record?.timer !== undefined ||
    record?.focusPending === true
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
  void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
  // The cache's `fetch` action has dated this fetch by now (`begun`), so its failure can be told
  // from another's.
  const fetched = state.queries.get(hash);
  if (fetched?.begun !== undefined) fetched.driven = fetched.begun;
}

function refreshWait(state: SchedulerState, hash: string, now: number): number {
  const record = state.queries.get(hash);
  const lastRead = Math.max(record?.started ?? -Infinity, record?.settled ?? -Infinity);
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
    const record = recordOf(state, hash);
    window.clearTimeout(record.timer);
    record.timer = undefined;
    record.focusPending = true;
  }
  const fetch = () => {
    for (const query of queries) {
      const hash = query.queryHash;
      if (cache.get(hash) !== query) continue;
      recordOf(state, hash).focusPending = false;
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

/** Drops the fetch a query owes, with the failure of this scheduler's fetch counted against it
 *  (`failed`), and with the last one the subscription the hidden page held (`holdUntilShown`), so
 *  no client stays subscribed to the page's visibility once it owes no fetch. */
function forgive(state: SchedulerState, hash: string): void {
  state.owed.delete(hash);
  const record = state.queries.get(hash);
  if (record !== undefined) record.failed = undefined;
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
  recordOf(state, hash).timer = window.setTimeout(() => {
    const record = state.queries.get(hash);
    if (record !== undefined) record.timer = undefined;
    drive(state, queryClient, hash);
  }, ms);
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
    if (state.queries.get(hash)?.focusPending === true) continue;
    // An already owed half must wait beside its peer when a hidden page becomes visible.
    if (!state.owed.has(hash)) owe(state, query, nextTurn(state));
    if (!state.owed.has(hash)) continue;
    recordOf(state, hash).focusPending = true;
    pending.push(query);
  }
  if (pending.length !== 0) driveInboxTogether(state, queryClient, pending, delay);
}

/**
 * Refreshes the queries `targets` reach, or, with no targets, every query the app holds but the
 * live-owned ones and GitHub reads (the whole-cache refresh after an incomplete replay), through
 * the rules above. The queries a component reports on screen (`queryScreenState`) come first, then
 * the rest, each part in the order it was reached. With `heard`, `targets` are the feed's batch of
 * events, each heard as it arrived (`hearRefresh`): a query one of them reached by a target with no
 * test of its data is owed from the arrival of the last of them that reaches it, and one whose
 * answer a fetch begun after that arrival has already brought is paid, so nothing is marked or read
 * for it. Any other refresh is owed from now: of a query only tested targets reached, whose first
 * read may have taken a sibling's answer from before the event inside the window, since no debt
 * was heard for it; the whole cache's after a gap, whose events nothing heard; and one asked apart
 * from the feed.
 */
export function refreshQueries(
  queryClient: QueryClient,
  targets?: readonly RefreshTarget[],
  { heard = false }: { readonly heard?: boolean } = {}
): void {
  const state = schedulerFor(queryClient);
  const cache = queryClient.getQueryCache();
  const since = nextTurn(state);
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
        const record = recordOf(state, query.queryHash);
        const pending = record.deferred;
        record.deferred = {
          since: Math.max(pending?.since ?? since, since),
          when: [...(pending?.when ?? []), ...condition],
        };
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
  // The turn each accepted query is owed from; one already paid (above) is left out.
  const owedFrom = new Map<Query, number>();
  for (const query of accepted) {
    const record = state.queries.get(query.queryHash);
    const turns = heard && targets !== undefined ? heardTurns(state, query) : undefined;
    const arrivedAt = turns?.heard === undefined ? undefined : turns.arrived;
    if (arrivedAt === undefined || !((record?.answered ?? 0) > arrivedAt)) {
      owedFrom.set(query, arrivedAt ?? since);
    }
  }
  const inbox = focusManager.isFocused()
    ? accepted.filter(
        (query) =>
          owedFrom.has(query) &&
          query.meta?.sharesInboxRead === true &&
          query.isActive() &&
          query.state.fetchStatus === "idle" &&
          state.queries.get(query.queryHash)?.focusPending !== true
      )
    : [];
  const together = inbox.length > 1 ? new Set(inbox) : undefined;
  for (const query of accepted) {
    const from = owedFrom.get(query);
    if (from !== undefined) {
      owe(state, query, from);
      if (!together?.has(query)) drive(state, queryClient, query.queryHash);
    }
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
  }
  if (together !== undefined) driveInboxTogether(state, queryClient, inbox);
}
