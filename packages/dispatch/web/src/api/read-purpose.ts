/**
 * What each read of the page is for, decided once for each fetch of a query and carried to the
 * request as `Dispatch-Web-Read`: `initial`, a read of the page's first load; `interactive`, a
 * read a person's own press, key, navigation or write asked for; `background`, a refresh no one
 * asked for at that moment, which alone waits for the browser's shared budget of background starts
 * (`background-admission.ts`). `DispatchQueryClient` (`query-client.ts`) decides it in the wrapper
 * every query function runs through, as the function is first called for a fetch, and keeps it for
 * that fetch - each retry TanStack makes within the fetch, each page an infinite query reads in it -
 * by the fetch's own promise (`Query.promise`, the one TanStack's retryer keeps from the fetch's
 * start to its end). It takes, in this order:
 *
 * 1. what the fetch says itself, in TanStack's fetch metadata (`ReadFetchMeta`): the scheduler's
 *    refresh says `background` and where it comes from (`query-refresh.ts`), and the refetches
 *    `DispatchQueryClient` starts itself say the purpose of the call that asked for them;
 * 2. what the call in progress that started it says (`readingAs`), when it started inside one: a
 *    `fetchQuery`, `prefetchQuery` or `ensureQueryData` of the app's is a person's unless its
 *    caller says otherwise, as is every `invalidateQueries`, `refetchQueries` and `resetQueries`;
 *    an automatic caller says `background` (`readInBackground`), as do TanStack's query-cache
 *    callbacks for focus and reconnect;
 * 3. a page TanStack reads more of (`fetchNextPage`), which only a person's Show more asks for
 *    unless its caller says otherwise as above;
 * 4. the scope open as it starts: the page's first load (`initial`), or a person's press or
 *    navigation (`interactive`), each closing by the rule below;
 * 5. else `background`: every mount outside a scope, including an unnamed fetch the network
 *    paused before any scope opened. Interval, focus and reconnect refetches read `background`
 *    even inside a scope. A scope stays open while a person's read is out, and while what the
 *    page shows as it waits holds it (`useReadScopeHold`). An automatic refetch must not take that
 *    person's purpose or skip the background budget. Each query-cache focus or reconnect callback
 *    therefore declares `background` for the fetches it starts (`declaring`), and so does the
 *    callback of each interval TanStack sets (`refetchingInBackground`).
 *
 * A call says its purpose for the fetches it starts while it runs, and for nothing after it: the
 * declaration lasts exactly as long as the synchronous call (TanStack starts a fetch, and calls its
 * query function, inside the call that asked for it), so a call that found the cache fresh and
 * started nothing leaves nothing behind for a later fetch to take, and no asynchronous "current
 * request" is kept anywhere. A fetch the network paused as it started (TanStack's `networkMode`
 * holds it offline) calls its function only once the network returns; it takes its call's purpose
 * as the call ends. An unnamed automatic fetch paused outside every scope records only that fact,
 * without deciding its read: a later scope cannot claim it, but a person's promotion still can.
 * A refetch `DispatchQueryClient` holds behind a read already out carries the purpose of the call
 * that asked for it to the fetch it starts once that read settles. A read the page makes outside
 * every query - the lines a GitHub line link names, drawn under it - takes rules 4 and 5 as it
 * starts, from the scopes of the page's client (`readOutsideQueries`).
 *
 * The scopes. The page-load scope opens as the page loads (`main.tsx`), and a person's scope
 * opens at each press or key (`watchReadGestures`; a key typed into a field is no press) and at
 * each navigation (`useNavigationReadScope`); an explicit Retry opens one itself. A scope takes
 * every fetch with no purpose of its own that starts while it is open. A fetch that explicitly
 * reads for a person, or that a person's read promotes, joins the open scope too, including while
 * the network holds it paused. It closes once every read it took has settled - an answer, an
 * error or a cancel - and no read has joined it for `READ_SCOPE_QUIET_MS`; it never opens again,
 * and an automatic background read never joins one merely because it is open. That rule holds
 * because of what React and TanStack do between a press, a navigation or an answer and the reads
 * it mounts:
 *
 * - TanStack starts a mounted query's fetch as its observer subscribes, which `useQuery` does from
 *   a passive effect of the commit that mounted it, and calls the query function inside that
 *   fetch, synchronously.
 * - A press: React renders the update of a discrete event (a click, a key) synchronously, and runs
 *   that render's passive effects at the end of the same commit, so the reads a press mounts start
 *   before its event's task ends. The scope opened as the event reached the window, in its capture
 *   phase, before any handler ran.
 * - A navigation: the router renders the new location as such an update too (the page's
 *   `BrowserRouter` uses no transition), and `useNavigationReadScope` opens the scope in a layout
 *   effect, which React runs for the whole commit before any of its passive effects: before the
 *   new address's mounts subscribe.
 * - An answer: a read that lands notifies its observers in a task TanStack schedules
 *   (`notifyManager`, `setTimeout` 0), and the store update it makes re-renders synchronously, so
 *   the reads that wait for it start in that task. An update a passive effect schedules - the
 *   shell drawn once the sign-in check has answered - renders in React's scheduled, time-sliced
 *   tasks, within a few frames: the quiet wait covers both.
 * - What the page shows while it waits for code or for a read it needs first - a lazy route's
 *   Suspense fallback, the shell's skeleton - holds every scope open as it was mounted
 *   (`useReadScopeHold`), since a chunk can take longer than any wait: the commit that unmounts the
 *   placeholder mounts what it stood for, whose reads then join the scope the placeholder held.
 *   A document's editor holds them the same way from its mount until it has opened and its
 *   text's first references have subscribed (`DocumentReferences`), since its socket, its code
 *   and its build can take longer than any wait too; it lets them go there, where those reads
 *   keep the scope open as any read does, and holds nothing through the rest of its life.
 * - The page-load scope starts its quiet wait only from its first read: no fetch can start before
 *   the page's first render, which reads who is signed in, however long the page's script takes
 *   to load after `main.tsx` opened the scope. A person's scope starts it as it opens, so a press
 *   that mounts nothing closes its scope a wait later.
 * - A visibility or online event closes a person's scope at once only when no joined fetch or
 *   component hold keeps it open. Automatic refetches declare `background` at the query cache,
 *   after TanStack has awaited paused mutations, without closing an owned scope or changing the
 *   reads of promises it merely continues.
 *
 * A person's read that meets a background fetch of the same query still waiting to send - a
 * prefetch, a refetch or an invalidation that joins the fetch already out rather than starting
 * another - promotes it (`ReadOwner.promoted`): a wait for the budget ends at once, and its
 * attempts name `interactive` from then on (`attemptReadKind`). So does a mount while a scope is
 * open - the thread a click opens, the page a navigation draws, a read of the page's first load -
 * that finds such a fetch out: TanStack's observer joins that fetch rather than starting another,
 * so the read the person waits on would otherwise wait behind the budget, which no read of a
 * person's does. A press that joins such a fetch with no call of the client and no mount says so
 * itself (`promoteFetchOut`). The thread list's Show the next 20 and a failed read's Retry both
 * join a fetch this way. An automatic refetch keeps its background purpose while the failure
 * and Retry stay drawn. Retry is busy only while a person waits on the fetch (`personWaitsOn`).
 * A GitHub snippet drawn while a scope is open that joins its read still out, which no query
 * makes, promotes that read the same way (`joinOutsideRead`).
 * A fetch the network paused as it started has no read yet.
 * Its function has not run.
 * A person's read that meets it marks that fetch unless its metadata already names an initial
 * or interactive read. Its first call then decides its read as one already promoted.
 * That mark goes once the query is idle with no read decided for it, or once
 * the query leaves the cache. A fetch whose query leaves the cache is released
 * (`ReadOwner.released`), so a wait to send it ends without sending.
 *
 * A fetch that is no longer its query's fetch out ends (`ReadOwner.ended`). That is so once
 * TanStack gave it up with a cancel (`cancelQueries`) or a reset, either of which leaves the query
 * idle without it; once a newer fetch took its place, as a `refetch()` or a `fetchNextPage()` that
 * cancels the fetch out does; and once it settled. The cache's notice of the change ends it at
 * once, and so does the newer fetch's first call of its function. A wait to send an ended fetch
 * ends without sending, and an attempt that the budget admitted meanwhile is not sent: TanStack
 * would drop its answer.
 *
 * A caller no person stands behind can give up a query's fetch out and ask the query again: a
 * correction an event writes over a read out does (`corrected-post.ts`). A person who waits on
 * the fetch given up then waits on the one asked in its place (`DispatchQueryClient`). So that
 * caller asks it for the purpose of the fetch it gives up, where that fetch is a person's or one a
 * person's read has met, and as a background read otherwise (`readInPlaceOf`).
 *
 * A targeted refresh of a query whose fetch out is a whole-query background read no person's read
 * has met, `targeted` or `recovery` alike, that has composed nothing of its answer yet can answer
 * that refresh (`retargetFetchOut`). All of its answer is composed after the refresh was asked.
 * The scheduler waits for that fetch, or a newer whole-query replacement, to answer; cancellation
 * without such a replacement leaves the refresh owed. A fetch has begun to compose its answer
 * once an attempt of it was handed to transport, or once its read was given to fetches of other
 * queries (`readingAs`), whose answers it may build on (`ReadOwner.composing`), and from then on it
 * answers no refresh asked later. A targeted refresh also moves a background read of the whole-cache
 * refresh after an incomplete replay (`recovery`) that no person's read has met to `targeted`
 * (`ReadOwner.targeted`), whether or not it has composed: from then on its attempts wait for the
 * budget as a targeted read's. A fetch the network paused as it started has no read yet, since
 * its function has not run, and answers no refresh, since it may be given up before it ever runs.
 * Where its fetch metadata says a recovery read, a targeted refresh marks that fetch, and the
 * fetch's first call of its function decides its read as a recovery read already moved to
 * `targeted`. The mark goes once the query is idle with no read decided for it, or once the query
 * leaves the cache. `fetchOutComposesAfterNow` asks, and moves nothing, whether the fetch out
 * composes its whole answer after now: a whole-query background read no person's read has met
 * that has composed nothing, or a whole-query fetch with no read yet whose fetch metadata says
 * a recovery read. A next- or previous-page fetch (`fetchMore`) refreshes no held pages, so
 * neither call treats it as answering a refresh.
 *
 * Each fetch's query function is handed a client bound to the fetch's read, which it reads through
 * `readerOf`: the wrapper adds it to the very context object TanStack made for the call, with
 * `Object.defineProperty`, and reads nothing else of it. TanStack makes the context's `signal` a
 * getter whose first read tells it the query function takes charge of cancelling its own request,
 * and then cancels the fetch, and puts back the state from before it, once its last observer
 * leaves; a copy of the context would read it, and an automatic refresh nobody renders any more
 * would be thrown away rather than land its answer.
 */
import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
  type QueryState,
  type TimeoutCallback,
  type TimeoutProvider,
  timeoutManager,
  useQueryClient,
} from "@tanstack/react-query";
import { useLayoutEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import {
  api,
  type DispatchApiClient,
  MissingReadContextError,
  type WriteOnlyApiClient,
} from "./client";
import {
  attemptOrigin,
  type ReadOrigin,
  type ReadOwner,
  type ReadPurpose,
  type ReadRequestContext,
} from "./request-context";

/** How long a scope stays open with no read of its own out and none joining it before it closes:
 *  longer than the frames React takes to draw what a press, a navigation or an answer led to and
 *  subscribe its reads (the module's comment says why), and short enough that a refresh TanStack
 *  starts on its own soon after is rarely taken for a person's. */
export const READ_SCOPE_QUIET_MS = 500;

/** A person's read: what every imperative refetch, prefetch and fetch of the app reads unless its
 *  caller says otherwise (`readingAs`). */
export const INTERACTIVE_READ: ReadRequestContext = Object.freeze({ purpose: "interactive" });

/** A background read some event, owner or timer of the page asked for on its own: what an
 *  automatic caller of an imperative refetch says (`readInBackground`), what TanStack's interval
 *  refetches read (`refetchingInBackground`), and what a fetch with no purpose of its own reads
 *  outside every scope. */
export const BACKGROUND_READ: ReadRequestContext = Object.freeze({
  origin: "targeted",
  purpose: "background",
});

/** A read of the page's first load, as the page-load scope decides one: what a fetch asked in
 *  place of such a read reads (`readInPlaceOf`). */
const INITIAL_READ: ReadRequestContext = Object.freeze({ purpose: "initial" });

/** TanStack's fetch metadata, whose declaration it exports under no name a module could merge
 *  more members into. */
type TanStackFetchMeta = NonNullable<QueryState["fetchMeta"]>;

/** TanStack's fetch metadata (`query.fetch(options, { meta })`, kept as `query.state.fetchMeta`
 *  from the fetch's start to the next fetch's) with what a fetch says of its own read: its purpose
 *  and, for a background read, where it comes from. Only Dispatch writes these two
 *  (`readFetchMeta`). */
export interface ReadFetchMeta extends TanStackFetchMeta {
  readonly read?: ReadPurpose;
  readonly origin?: ReadOrigin;
}

/** The fetch metadata of a fetch that is a `read`: for a background read, where its next attempt
 *  comes from (`attemptOrigin`). */
export function readFetchMeta(read: ReadRequestContext): ReadFetchMeta {
  return read.purpose === "background"
    ? { origin: attemptOrigin(read), read: "background" }
    : { read: read.purpose };
}

/** One fetch's read: the fetch (its promise; none for a query function called outside a query of
 *  the cache), its read context, the client bound to it, and what promotes, releases and ends it
 *  (`ReadOwner`). `composesAfter` answers whether the fetch composes its whole answer after now:
 *  it is a whole-query background read no person's read has met, and it has composed nothing yet.
 *  `retarget` answers, as `composesAfter` does, whether it can answer a targeted refresh asked now,
 *  and moves it to `targeted` where it is a recovery read no person's read has met
 *  (`retargetFetchOut`). */
interface FetchRead {
  readonly fetch: Promise<unknown> | undefined;
  readonly context: ReadRequestContext;
  readonly reader: DispatchApiClient;
  readonly promote: () => void;
  readonly release: () => void;
  readonly end: () => void;
  readonly composesAfter: () => boolean;
  readonly retarget: () => boolean;
}

/** A fetch out with no read decided yet (its promise), and what its read is decided as once its
 *  function first runs: promoted, where a person's read met it (`promote`), moved to `targeted`,
 *  where a targeted refresh reached it (`retarget`), or outside every scope where an unnamed
 *  automatic fetch paused before any scope opened (`unscoped`). Promotion still wins. */
interface FetchMark {
  readonly fetch: Promise<unknown>;
  promoted: boolean;
  retargeted: boolean;
  unscoped: boolean;
}

/** The promise of `query`'s fetch that is out, fetching or paused by the network, else undefined:
 *  only `idle` says no fetch is out. */
export function fetchOut(query: Query): Promise<unknown> | undefined {
  return query.state.fetchStatus === "idle" ? undefined : query.promise;
}

/** Whether `read`'s fetch is `query`'s fetch out now: the query's promise, with the query
 *  fetching or paused by the network. */
function isOut(query: Query, read: FetchRead): boolean {
  return (
    read.fetch !== undefined && read.fetch === query.promise && query.state.fetchStatus !== "idle"
  );
}

/** The fetch metadata of `query`'s fetch out where that fetch has no read decided yet, `read`
 *  being the query's last decided one, and null where it has one or no fetch is out. The network
 *  paused such a fetch as it started: it calls its function once the network returns. */
function undecidedMeta(query: Query, read: FetchRead | undefined): ReadFetchMeta | null {
  const fetch = query.promise;
  if (fetch === undefined || query.state.fetchStatus === "idle" || read?.fetch === fetch) {
    return null;
  }
  // Read as what `ReadFetchMeta` says, as `#decide` reads it.
  return query.state.fetchMeta as ReadFetchMeta | null;
}

/** Whether `query`'s fetch out has no read decided yet, `read` being the query's last decided
 *  one, and says in its fetch metadata that it is a background read of the whole-cache refresh
 *  after an incomplete replay (`readFetchMeta`). */
function undecidedRecovery(query: Query, read: FetchRead | undefined): boolean {
  const meta = undecidedMeta(query, read);
  return meta?.read === "background" && meta.origin === "recovery";
}

/** Where the wrapper puts a fetch's read on the query function's context: a key no other code
 *  can name, read only through `readerOf` and `readContextOf`. */
const BOUND_READ = Symbol("dispatch read");

/** What a query function is handed: TanStack's context, which the wrapper added the fetch's read
 *  to. Only its key is named, so any query's context, an infinite query's included, is one. */
interface QueryFunctionContextLike {
  readonly queryKey: QueryKey;
}

function boundRead(context: QueryFunctionContextLike): FetchRead {
  const read: FetchRead | undefined = Reflect.get(context, BOUND_READ);
  if (read === undefined) throw new MissingReadContextError();
  return read;
}

/** The client a query function reads through: bound to its fetch's read, so each request names
 *  that read's purpose. A query client that binds none - a plain `QueryClient` - hands none, and
 *  this throws `MissingReadContextError`. */
export function readerOf(context: QueryFunctionContextLike): DispatchApiClient {
  return boundRead(context).reader;
}

/** The read context of a query function's fetch (`readerOf`'s client carries it): for a function
 *  that starts fetches of its own as part of its read (`readingAs`), or listens to its fetch being
 *  promoted or released (`ReadOwner`). */
export function readContextOf(context: QueryFunctionContextLike): ReadRequestContext {
  return boundRead(context).context;
}

/**
 * One scope (the module's comment says what opens each and the rule that closes it): open from
 * its making until no read it took is out, nothing holds it, and none has joined it for
 * `READ_SCOPE_QUIET_MS`. `armed`: whether that wait starts as it opens (a person's scope) or only
 * from its first read (the page's load).
 */
class ReadScope {
  readonly purpose: "initial" | "interactive";
  #open = true;
  #out = 0;
  readonly #joined = new WeakSet<Promise<unknown>>();
  #holds = 0;
  #quiet: number | undefined;

  constructor(purpose: "initial" | "interactive", armed: boolean) {
    this.purpose = purpose;
    if (armed) this.rearm();
  }

  get open(): boolean {
    return this.#open;
  }

  /** Takes `fetch` once: the scope stays open until it settles, however it ends, and a wait
   *  after. Joining the same promise again changes nothing. */
  join(fetch: Promise<unknown>): void {
    if (this.#joined.has(fetch)) return;
    this.#joined.add(fetch);
    this.#out += 1;
    this.#disarm();
    const settled = () => {
      this.#out -= 1;
      this.rearm();
    };
    fetch.then(settled, settled);
  }

  /** Holds the scope open until the answered function is called (once; again does nothing). */
  hold(): () => void {
    this.#holds += 1;
    this.#disarm();
    let held = true;
    return () => {
      if (!held) return;
      held = false;
      this.#holds -= 1;
      this.rearm();
    };
  }

  /** Starts the quiet wait over, if nothing holds the scope open. */
  rearm(): void {
    this.#disarm();
    if (!this.#open || this.#out > 0 || this.#holds > 0) return;
    this.#quiet = window.setTimeout(() => {
      this.#quiet = undefined;
      this.#open = false;
    }, READ_SCOPE_QUIET_MS);
  }

  /** Closes an unowned scope at once; a joined fetch or component hold keeps it open. */
  endIfUnowned(): void {
    if (this.#out > 0 || this.#holds > 0) return;
    this.#open = false;
    this.#disarm();
  }

  #disarm(): void {
    window.clearTimeout(this.#quiet);
    this.#quiet = undefined;
  }
}

/** Each `DispatchQueryClient`'s purposes, for the functions below that the page calls with the
 *  client it holds (`useQueryClient`), which do nothing for a client that keeps none. */
const readPurposes = new WeakMap<QueryClient, ReadPurposes>();

/** The purposes of the page's client, whose page-load scope the page opened
 *  (`openPageLoadScope`): the scopes a read made outside every query starts in
 *  (`readOutsideQueries`). */
let pagePurposes: ReadPurposes | undefined;

/** A signal nothing aborts: a read made outside every query is targeted from the start
 *  (`readOutsideQueries`). */
const NEVER = new AbortController().signal;

/** The queries whose fetch began during the callback of an interval TanStack set, while that
 *  callback runs, each with the purposes of its client (`refetchingInBackground`); undefined
 *  outside such a callback. */
let intervalStarts: Map<Query, ReadPurposes> | undefined;

/**
 * The reads of one `DispatchQueryClient` (the module's comment says how each is decided): each
 * fetch's read, the purpose the call in progress declares, and the scopes. `api` is the client
 * each fetch's reader is bound from.
 */
export class ReadPurposes {
  readonly #api: WriteOnlyApiClient;
  /** Each query's last fetch's read, by the query: the one current while its fetch is out. */
  readonly #reads = new WeakMap<Query, FetchRead>();
  /** What befell each query's fetch out before its read was decided - the network paused it as
   *  it started - which its read is decided with (`#decide`): a person's read met it (`promote`),
   *  a targeted refresh reached it (`retarget`), or no scope was open as an unnamed automatic fetch
   *  paused. A mark goes once its query is idle or leaves the cache, so it holds no settled promise. */
  readonly #marks = new WeakMap<Query, FetchMark>();
  /** The read the synchronous call in progress declares for the fetches it starts (`declaring`),
   *  and the queries whose fetch began during it. */
  #declared: ReadRequestContext | undefined;
  #started: Set<Query> | undefined;
  #pageLoad: ReadScope | undefined;
  #interactive: ReadScope | undefined;

  constructor(client: QueryClient, api: WriteOnlyApiClient) {
    this.#api = api;
    readPurposes.set(client, this);
    const cache = client.getQueryCache();
    // QueryClient awaits paused mutations before calling these cache methods. Declare background
    // only for the actual cache callback: fresh fetches take it, including paused starts as the
    // call ends, while continued promises keep their reads and marks. Preserve the cache's method
    // and receiver; no declaration covers the mutation wait or an explicit call during that wait.
    for (const method of ["onOnline", "onFocus"] as const) {
      const automatic = cache[method];
      cache[method] = () => this.declaring(BACKGROUND_READ, () => automatic.call(cache));
    }
    // One subscription for the client: a fetch that begins inside a declaring call or an
    // interval's callback is noted for it, a query that leaves the cache releases its fetch's read
    // and drops its mark (`#marks`), a query left idle drops its mark, a change after which a
    // fetch is no longer its query's fetch out ends that fetch's read, and a mount while a scope
    // is open - TanStack adds the observer to its query before it fetches, and joins a fetch
    // already out - promotes that fetch, as a person's imperative read does (the module's comment
    // says why).
    cache.subscribe((event) => {
      if (event.type === "removed") {
        this.#reads.get(event.query)?.release();
        this.#marks.delete(event.query);
        return;
      }
      if (event.type === "observerAdded") {
        if (this.#pageLoad?.open === true || this.#interactive?.open === true) {
          this.promote(event.query);
        }
        return;
      }
      if (event.type !== "updated") return;
      // A cancel or a reset leaves the query idle without the fetch, a settled fetch leaves it
      // idle, and a newer fetch the network paused as it started takes the query's promise. A
      // newer fetch that calls its function at once ends the one before there (`#readOf`).
      const read = this.#reads.get(event.query);
      if (read !== undefined && !isOut(event.query, read)) read.end();
      // A fetch given up before its function ran - a cancel or a reset while the network paused
      // it - leaves its query idle with no read decided for it, and its mark goes. A fetch whose
      // read was decided took its mark then (`#decide`).
      if (event.query.state.fetchStatus === "idle") this.#marks.delete(event.query);
      if (event.action.type === "fetch") {
        this.#started?.add(event.query);
        intervalStarts?.set(event.query, this);
      }
      if (event.action.type === "pause") {
        // The retryer exists by its pause notice. Join a requested first fetch without deciding
        // its read; a later pause of an already-decided automatic fetch must not join the scope.
        const fetch = fetchOut(event.query);
        if (fetch === undefined || read?.fetch === fetch) return;
        const meta = undecidedMeta(event.query, read);
        const declared = this.#declaredRead();
        const scope = this.#scope();
        const purpose =
          meta?.read ??
          declared?.purpose ??
          (meta?.fetchMore === undefined ? scope?.purpose : "interactive");
        if (purpose === "initial" || purpose === "interactive") {
          scope?.join(fetch);
        } else if (
          meta?.read === undefined &&
          meta?.fetchMore === undefined &&
          declared === undefined &&
          scope === undefined
        ) {
          // Keep only the absence of a scope at this unnamed fetch's pause. Deciding every paused
          // read now would let an undecided background fetch answer a targeted refresh too early.
          this.#markOf(event.query, fetch).unscoped = true;
        }
      }
    });
  }

  /** Adds to `context`, the context TanStack made for this call of a query function of `query`,
   *  the read of the fetch the call belongs to, deciding it on the fetch's first call. `query` is
   *  absent for a function called outside a query of the cache. */
  bind(query: Query | undefined, context: object): void {
    Object.defineProperty(context, BOUND_READ, { value: this.#readOf(query) });
  }

  /** The read a fetch an imperative call starts now takes: what the call in progress declares
   *  (`#declaredRead`), else a person's. */
  imperativeRead(): ReadRequestContext {
    return this.#declaredRead() ?? INTERACTIVE_READ;
  }

  /** Runs `call`, every fetch it starts taking `read` (`readingAs`), and answers what it answers.
   *  A fetch whose read `read` is may build its answer on theirs from now on: it is composing
   *  (`ReadOwner.composing`). */
  declaring<T>(read: ReadRequestContext, call: () => T): T {
    read.query?.composing();
    const declared = this.#declared;
    const started = this.#started;
    const ours = new Set<Query>();
    this.#declared = read;
    this.#started = ours;
    try {
      return call();
    } finally {
      // A fetch this call started whose query function has not run - the network paused it as it
      // started, and it calls its function once the network returns - takes the call's read now.
      for (const query of ours) this.decidePaused(query);
      this.#declared = declared;
      this.#started = started;
    }
  }

  /** Decides now the read of `query`'s fetch out where its function has not run yet, as the call
   *  in progress declares it (`#declaredRead`): the network paused that fetch as it started, and
   *  it calls its function once the network returns. A fetch whose read is decided keeps it. */
  decidePaused(query: Query): void {
    if (query.promise !== undefined && this.#reads.get(query)?.fetch !== query.promise) {
      this.#readOf(query);
    }
  }

  /** What the call in progress declares for the fetches it starts: its own read (`declaring`),
   *  else a background read inside the callback of an interval TanStack set
   *  (`refetchingInBackground`), else nothing. */
  #declaredRead(): ReadRequestContext | undefined {
    return this.#declared ?? (intervalStarts === undefined ? undefined : BACKGROUND_READ);
  }

  /** Promotes the fetch of `query` out now when a person's read meets it.
   *  It joins the open scope through settlement, even while the network holds it paused.
   *  A fetch paused before its function ran is marked if it names no purpose or says background.
   *  Its first call then decides its read as one already promoted.
   *  A fetch that has settled is left as it was. */
  promote(query: Query): void {
    const fetch = fetchOut(query);
    if (fetch === undefined) return;
    this.#scope()?.join(fetch);
    const read = this.#reads.get(query);
    if (read !== undefined && isOut(query, read)) {
      read.promote();
      return;
    }
    const purpose = undecidedMeta(query, read)?.read;
    if (purpose === undefined || purpose === "background") {
      this.#markOf(query, fetch).promoted = true;
    }
  }

  /** Answers whether the fetch of `query` out now can answer a targeted refresh, and moves it to
   *  `targeted` where it is a recovery read (`retargetFetchOut`). A fetch out with no read decided
   *  yet answers no refresh, since it may be given up before it runs; where its fetch metadata says
   *  a recovery read, it is marked, so its read is decided as one already moved. Next- or
   *  previous-page fetches answer false, but recovery reads are still moved. */
  retarget(query: Query): boolean {
    const read = this.#reads.get(query);
    if (read !== undefined && isOut(query, read)) return read.retarget();
    const fetch = query.promise;
    if (fetch !== undefined && undecidedRecovery(query, read)) {
      this.#markOf(query, fetch).retargeted = true;
    }
    return false;
  }

  /** Whether the fetch of `query` out composes its whole answer after now
   *  (`fetchOutComposesAfterNow`), excluding next- or previous-page fetches. It moves nothing. */
  composesAfter(query: Query): boolean {
    const read = this.#reads.get(query);
    if (read !== undefined && isOut(query, read)) return read.composesAfter();
    return query.state.fetchMeta?.fetchMore === undefined && undecidedRecovery(query, read);
  }

  /** What a fetch asked in place of `query`'s fetch out reads for where that fetch is a person's
   *  (`readInPlaceOf`): its own purpose for an initial or interactive read, and a person's for a
   *  background read a person's read has met (`promote`). Undefined for a background read no
   *  person's read has met, and where no fetch is out. A fetch out with no read decided yet is
   *  read by its fetch metadata and its mark (`#marks`). */
  inPlaceOf(query: Query): ReadRequestContext | undefined {
    const read = this.#reads.get(query);
    let purpose: ReadPurpose | undefined;
    let promoted: boolean;
    if (read !== undefined && isOut(query, read)) {
      purpose = read.context.purpose;
      promoted = read.context.query?.promoted.aborted === true;
    } else {
      const fetch = fetchOut(query);
      const mark = this.#marks.get(query);
      purpose = undecidedMeta(query, read)?.read;
      promoted = fetch !== undefined && mark?.fetch === fetch && mark.promoted;
    }
    if (purpose === "initial") return INITIAL_READ;
    if (purpose === "interactive" || promoted) {
      return INTERACTIVE_READ;
    }
    return undefined;
  }

  /** Opens the page-load scope, once for the client's life: asked again, even once it has closed,
   *  it opens nothing. */
  openPageLoad(): void {
    this.#pageLoad ??= new ReadScope("initial", false);
  }

  /** Opens a person's scope, or starts the quiet wait of the one open over. */
  openInteractive(): void {
    if (this.#interactive?.open === true) this.#interactive.rearm();
    else this.#interactive = new ReadScope("interactive", true);
  }

  /** Closes a person's unowned scope at a browser event; a fetch or component hold keeps it open. */
  endInteractive(): void {
    this.#interactive?.endIfUnowned();
  }

  /** Holds every scope open now until the answered function is called. */
  hold(): () => void {
    const releases = [this.#pageLoad, this.#interactive].flatMap((scope) =>
      scope?.open === true ? [scope.hold()] : []
    );
    return () => {
      for (const release of releases) release();
    };
  }

  /** The scope open now: the page's first load takes precedence over a person's scope. */
  #scope(): ReadScope | undefined {
    return this.#pageLoad?.open === true
      ? this.#pageLoad
      : this.#interactive?.open === true
        ? this.#interactive
        : undefined;
  }

  /** The scope open now, which a read made outside every query starts in (`readOutsideQueries`):
   *  its purpose, and how it takes a read until that settles. */
  scopeNow():
    | { readonly purpose: "initial" | "interactive"; join(read: Promise<unknown>): void }
    | undefined {
    return this.#scope();
  }

  #readOf(query: Query | undefined): FetchRead {
    const fetch = query?.promise;
    const known = query === undefined ? undefined : this.#reads.get(query);
    if (known !== undefined && fetch !== undefined && known.fetch === fetch) return known;
    const read = this.#decide(query, fetch);
    if (query !== undefined && fetch !== undefined) {
      // The fetch before, if it was still out, is no longer the query's: this one took its place.
      known?.end();
      this.#reads.set(query, read);
    }
    return read;
  }

  /** The mark of `fetch`, `query`'s fetch out with no read decided yet, made where it has none. A
   *  new mark takes the place of one a fetch before it left. */
  #markOf(query: Query, fetch: Promise<unknown>): FetchMark {
    const known = this.#marks.get(query);
    if (known?.fetch === fetch) return known;
    const mark: FetchMark = { fetch, promoted: false, retargeted: false, unscoped: false };
    this.#marks.set(query, mark);
    return mark;
  }

  #decide(query: Query | undefined, fetch: Promise<unknown> | undefined): FetchRead {
    // Read as what `ReadFetchMeta` says, since TanStack names no type to merge it into; only
    // Dispatch writes its `read` and `origin` (`readFetchMeta`).
    const meta = (query?.state.fetchMeta ?? null) as ReadFetchMeta | null;
    // A person's read met this fetch, a targeted refresh reached it, or no scope was open at its
    // unnamed pause. A mark left by a fetch that this one replaced goes too.
    const mark = query === undefined ? undefined : this.#marks.get(query);
    const marked = fetch !== undefined && mark?.fetch === fetch ? mark : undefined;
    if (query !== undefined) this.#marks.delete(query);
    const declared = this.#declaredRead();
    let purpose: ReadPurpose;
    let origin: ReadOrigin = "targeted";
    const scope = this.#scope();
    if (meta?.read !== undefined) {
      purpose = meta.read;
      origin = meta.origin ?? "targeted";
    } else if (declared !== undefined) {
      purpose = declared.purpose;
      if (declared.purpose === "background") origin = attemptOrigin(declared);
    } else if (meta?.fetchMore !== undefined) {
      purpose = "interactive";
    } else if (marked?.unscoped === true) {
      purpose = "background";
    } else {
      purpose = scope?.purpose ?? "background";
    }
    const promotion = new AbortController();
    const release = new AbortController();
    const ending = new AbortController();
    const targeting = new AbortController();
    let composing = false;
    const owner: ReadOwner | undefined =
      query === undefined
        ? undefined
        : Object.freeze({
            composing: () => {
              composing = true;
            },
            ended: ending.signal,
            promoted: promotion.signal,
            released: release.signal,
            targeted: targeting.signal,
          });
    const context: ReadRequestContext = Object.freeze(
      purpose === "background" ? { origin, purpose, query: owner } : { purpose, query: owner }
    );
    // A background read of the whole-cache refresh after an incomplete replay. Once a person's
    // read has met it (`promote`) it waits for no budget, and nothing moves it.
    const recovery = purpose === "background" && origin === "recovery";
    // A background read of the whole query no person's read has met that has composed nothing of
    // its answer yet, `targeted` or `recovery` alike: all of its answer is composed after now.
    const composesAfter = () =>
      meta?.fetchMore === undefined &&
      purpose === "background" &&
      !promotion.signal.aborted &&
      !composing;
    const read: FetchRead = {
      composesAfter,
      context,
      end: () => ending.abort(),
      fetch,
      promote: () => {
        if (purpose === "background") promotion.abort();
      },
      reader: this.#api.reading(context),
      release: () => release.abort(),
      // A recovery read that has composed part of its answer is moved all the same, so its next
      // attempts wait as targeted ones, but its answer holds what it composed before the refresh,
      // which it therefore does not answer. Any other read is moved nowhere.
      retarget: () => {
        if (recovery && !promotion.signal.aborted) targeting.abort();
        return composesAfter();
      },
    };
    // A background fetch a person's call started in passing, or one a person's read met before
    // its read was decided, is theirs from its first attempt.
    if (declared?.purpose === "interactive" || marked?.promoted === true) read.promote();
    // Only a person's read holds the scope: an explicitly automatic background fetch does not.
    if (fetch !== undefined && (purpose !== "background" || promotion.signal.aborted)) {
      scope?.join(fetch);
    }
    // Moved before its first attempt asks for a start, so that attempt waits as a targeted one. A
    // fetch promoted above stays as it is, since nothing moves a read a person's read has met.
    if (marked?.retargeted === true) read.retarget();
    return read;
  }
}

/** The read a fetch an imperative call on `client` starts now takes: what the call in progress
 *  declares (`readingAs`), else a person's. */
export function callerRead(client: QueryClient): ReadRequestContext {
  return readPurposes.get(client)?.imperativeRead() ?? INTERACTIVE_READ;
}

/**
 * Runs `call`, every fetch it starts on `client` taking `read`, and answers what `call` answers:
 * how a caller of an imperative refetch, prefetch or fetch (`invalidateQueries`, `fetchQuery`,
 * `fetchNextPage`, …) says what it reads for, where a person's is not it. A query function that
 * starts fetches of its own as part of its read passes its own read (`readContextOf`). It covers
 * the fetches `call` starts while it runs, and the refetch `DispatchQueryClient` holds behind a
 * read already out; a fetch started after `call` has returned is not its.
 */
export function readingAs<T>(client: QueryClient, read: ReadRequestContext, call: () => T): T {
  const purposes = readPurposes.get(client);
  return purposes === undefined ? call() : purposes.declaring(read, call);
}

/** `readingAs` a background read: what an automatic caller of an imperative refetch says - a
 *  timer's, an event's, a write's that no press of this page made. */
export function readInBackground<T>(client: QueryClient, call: () => T): T {
  return readingAs(client, BACKGROUND_READ, call);
}

/**
 * Runs `callback`, the callback of an interval TanStack set (a query's `refetchInterval`), as a
 * call inside `readInBackground` on every client: each fetch it starts reads `background`,
 * whatever scope is open (rule 5 of the module's comment). A fetch it started whose function has
 * not run - the network paused it as it started - takes that read as the callback ends, as a
 * fetch started inside `declaring` takes its call's.
 */
function refetchingInBackground(callback: TimeoutCallback): void {
  const outer = intervalStarts;
  const started = new Map<Query, ReadPurposes>();
  intervalStarts = started;
  try {
    callback();
  } finally {
    for (const [query, purposes] of started) purposes.decidePaused(query);
    intervalStarts = outer;
  }
}

/** A timer's id, as the global timers take it back. */
type SystemTimerId = ReturnType<typeof setTimeout>;

/** TanStack's timers (`timeoutManager`): each call reaches the global timer of that moment, as
 *  TanStack's default provider's does, so a test's fake clock still drives them. The callback of
 *  each interval runs in the background (`refetchingInBackground`). TanStack sets an interval for
 *  a query's `refetchInterval` alone. */
const backgroundIntervals: TimeoutProvider = {
  clearInterval: (intervalId) => clearInterval(intervalId as SystemTimerId | undefined),
  clearTimeout: (timeoutId) => clearTimeout(timeoutId as SystemTimerId | undefined),
  setInterval: (callback, delay) => setInterval(() => refetchingInBackground(callback), delay),
  setTimeout: (callback, delay) => setTimeout(callback, delay),
};

timeoutManager.setTimeoutProvider(backgroundIntervals);

/**
 * Promotes the fetch of `query` out on `client` where it is a background read
 * (`ReadOwner.promoted`): its wait for the budget ends at once, and its attempts name
 * `interactive` from then on. It is for a person's press that joins that fetch rather than
 * starting one, and so runs no call of the client and mounts nothing, either of which would
 * promote it. It joins the open scope until this fetch settles, including while the network
 * holds it paused. A fetch the network paused as it started has no read yet.
 * It is marked when its metadata names no purpose or says background.
 * Its first call then decides its read as one already promoted.
 * A fetch that has settled is left as it was.
 * A client that keeps no purposes promotes nothing.
 */
export function promoteFetchOut(client: QueryClient, query: Query): void {
  readPurposes.get(client)?.promote(query);
}

/** Promotes the fetch out of the query under `queryKey` on `client`, where the cache holds that
 *  query (`promoteFetchOut`): for a press that names the read it joins by its key. */
export function promoteFetchOutOf(client: QueryClient, queryKey: QueryKey): void {
  const query = client.getQueryCache().get(hashKey(queryKey));
  if (query !== undefined) promoteFetchOut(client, query);
}

/**
 * Answers whether the fetch of `query` out on `client` can answer a targeted refresh asked now:
 * true where it is a whole-query background read no person's read has met that has composed
 * nothing of its answer yet (`ReadOwner.composing`), `targeted` or `recovery` alike. All of its
 * answer is then composed after this call. The scheduler waits for that fetch or a newer whole-query
 * replacement to answer; cancellation without such a replacement restores its debt (`coverRefresh`
 * in `query-refresh.ts`). Where that fetch is a background read of the whole-cache refresh after
 * an incomplete replay (`recovery`) that no person's read has met, it also moves it to `targeted`,
 * whether or not it has composed: it waits for the budget as a targeted read from then on
 * (`ReadOwner.targeted`). A fetch the network
 * paused as it started has no read yet, and the answer for it is false, since it may be given up
 * before it runs: where its fetch metadata says a recovery read, it is marked, and its read is
 * decided as a recovery read already moved once its function first runs. A next- or previous-page
 * fetch (`fetchMore`) answers false, since it refreshes no held pages. A client that keeps no
 * purposes moves nothing.
 */
export function retargetFetchOut(client: QueryClient, query: Query): boolean {
  return readPurposes.get(client)?.retarget(query) ?? false;
}

/**
 * Whether the fetch of `query` out on `client` composes its whole answer after now: it is a
 * whole-query background read, `targeted` or `recovery`, that no person's read has met and that has
 * composed nothing of its answer yet (`ReadOwner.composing`), or it has no read decided yet - the
 * network paused it as it started - and its fetch metadata says a background read of the
 * whole-cache refresh after an incomplete replay (`recovery`, `readFetchMeta`). It moves nothing
 * (`retargetFetchOut` does). A next- or previous-page fetch (`fetchMore`), or a client that keeps
 * no purposes, answers false.
 */
export function fetchOutComposesAfterNow(client: QueryClient, query: Query): boolean {
  return readPurposes.get(client)?.composesAfter(query) ?? false;
}

/**
 * The read for a fetch of `query` on `client` that a caller no person stands behind asks in place
 * of the query's fetch out, which it gives up (the module's comment says why): that fetch's
 * purpose where it is an initial or interactive read, a person's where it is a background read a
 * person's read has met (`promoteFetchOut`), and a background read otherwise. It is read before
 * the fetch is given up: once given up, no fetch is out. A client that keeps no purposes answers
 * a background read.
 */
export function readInPlaceOf(client: QueryClient, query: Query): ReadRequestContext {
  return readPurposes.get(client)?.inPlaceOf(query) ?? BACKGROUND_READ;
}

/** Whether a person waits on the fetch of `query` out on `client`.
 *  An initial or interactive fetch counts.
 *  A background fetch counts only once a person's read has met it.
 *  A fetch paused before its function ran is read by its metadata and promotion mark.
 *  No fetch out, or a client that keeps no purposes, answers false. */
export function personWaitsOn(client: QueryClient, query: Query): boolean {
  return readPurposes.get(client)?.inPlaceOf(query) !== undefined;
}

/** Opens the page-load scope of `client`: `main.tsx` does as the page loads. Once for the client's
 *  life: once closed, nothing opens it again. From then on `client`'s scopes are the page's, which
 *  a read made outside every query starts in (`readOutsideQueries`). */
export function openPageLoadScope(client: QueryClient): void {
  pagePurposes = readPurposes.get(client);
  pagePurposes?.openPageLoad();
}

/**
 * Sends a read the page makes outside every query (a GitHub snippet drawn under its link) by
 * `send`, through the page's client bound to the read that rules 4 and 5 of the module's comment
 * decide as it starts. Where a scope of the page's client is open, the read takes that scope's
 * purpose, and the scope takes the read until it settles. Otherwise it is a targeted background
 * read: it waits for the browser's budget of background starts, and once `ended` aborts, a wait to
 * send ends without sending. Once `promoted` aborts, a person waits on it (`joinOutsideRead`): a
 * wait for its start ends at once, and its attempts name `interactive` from then on. Answers what
 * `send` answers.
 */
export function readOutsideQueries<T>(
  ended: AbortSignal,
  promoted: AbortSignal,
  send: (reader: DispatchApiClient) => Promise<T>
): Promise<T> {
  const scope = pagePurposes?.scopeNow();
  const read = send(
    api.reading(
      scope === undefined
        ? {
            origin: "targeted",
            purpose: "background",
            query: {
              composing: () => {},
              ended,
              promoted,
              released: ended,
              targeted: NEVER,
            },
          }
        : { purpose: scope.purpose }
    )
  );
  scope?.join(read);
  return read;
}

/** Joins `read`, a read made outside every query (`readOutsideQueries`) that a caller meets again
 *  while it is out, to the scope of the page's client open now, as a person's read that meets a
 *  query's background fetch joins that fetch: `promote` aborts the read's `promoted`, so a
 *  background read still waiting for its start goes at once, and the scope takes the read until it
 *  settles. With no scope open, the read stays as it is. */
export function joinOutsideRead(read: Promise<unknown>, promote: () => void): void {
  const scope = pagePurposes?.scopeNow();
  if (scope === undefined) return;
  promote();
  scope.join(read);
}

/** Opens a person's scope on `client`, as a press does (`watchReadGestures`): for a component
 *  whose reads follow a person's act by a pause of its own - a search typed, then read once the
 *  typing stops - which opens it as that pause ends, before the update that mounts the read. */
export function openInteractiveScope(client: QueryClient): void {
  readPurposes.get(client)?.openInteractive();
}

/** Opens a person's scope on `client`, then promotes the fetch out of the query under `queryKey`
 *  (`promoteFetchOutOf`): for a person's reach or Retry that asks for that read itself, before it
 *  enables, joins or refetches the read. A reach can come with no press the page watches
 *  (`watchReadGestures`): the pointer entering a picker is none. Each reach promotes again, since a
 *  background refetch of the read can be out after an earlier reach enabled it. */
export function requestQueryRead(client: QueryClient, queryKey: QueryKey): void {
  openInteractiveScope(client);
  promoteFetchOutOf(client, queryKey);
}

/** The events a person's press or key reaches the page by. */
const PRESSES = ["pointerdown", "click", "keydown"] as const;

/** Whether `event` is a key typed into a field: a character, or one taken back, with no modifier
 *  that makes it a command. Typing opens nothing; Enter, Escape, Tab, an arrow or a chord does. */
function typedIntoAField(event: Event): boolean {
  if (!(event instanceof KeyboardEvent) || event.ctrlKey || event.metaKey || event.altKey) {
    return false;
  }
  const { target } = event;
  const field =
    target instanceof HTMLInputElement ||
    target instanceof HTMLTextAreaElement ||
    (target instanceof HTMLElement && target.isContentEditable);
  return field && (event.key.length === 1 || event.key === "Backspace" || event.key === "Delete");
}

/**
 * Opens a person's scope on `client` at each press or key that reaches `page` (a key typed into a
 * field is none), in the event's capture phase at the window, before any handler of the page runs.
 * Visibility and online events close an unowned scope at once, but a joined fetch or component
 * hold keeps it open. TanStack's automatic refetches declare background at the query cache.
 * Answers what stops watching. `main.tsx` watches the page's window for its life.
 */
export function watchReadGestures(client: QueryClient, page: Window): () => void {
  const purposes = readPurposes.get(client);
  if (purposes === undefined) return () => {};
  const pressed = (event: Event) => {
    if (!typedIntoAField(event)) purposes.openInteractive();
  };
  const pageOwn = () => purposes.endInteractive();
  const options = { capture: true };
  for (const type of PRESSES) page.addEventListener(type, pressed, options);
  page.addEventListener("visibilitychange", pageOwn, options);
  page.addEventListener("online", pageOwn, options);
  return () => {
    for (const type of PRESSES) page.removeEventListener(type, pressed, options);
    page.removeEventListener("visibilitychange", pageOwn, options);
    page.removeEventListener("online", pageOwn, options);
  };
}

/** Opens a person's scope in the commit where the router's location changes - every navigation
 *  after the address the page loaded at - before that commit's mounts read (the module's comment
 *  says why it is in time). The app renders it once, inside its router. */
export function useNavigationReadScope(): void {
  const client = useQueryClient();
  const { key } = useLocation();
  const drawn = useRef(key);
  useLayoutEffect(() => {
    if (drawn.current === key) return;
    drawn.current = key;
    readPurposes.get(client)?.openInteractive();
  }, [client, key]);
}

/** Holds every scope open as the calling component mounts until it unmounts: for what the page
 *  shows while it waits for code or a read it needs first (a lazy route's Suspense fallback, the
 *  shell's skeleton), which can wait longer than the quiet wait. `held` false lets them go with
 *  the component still drawn, for a wait that ends before it unmounts - an editor's opening
 *  (`DocumentReferences`) - and true again holds the scopes open at that moment, if any. */
export function useReadScopeHold(held = true): void {
  const client = useQueryClient();
  useLayoutEffect(() => (held ? readPurposes.get(client)?.hold() : undefined), [client, held]);
}

/** For a read a component makes only once a person reaches for what shows it: whether a person
 *  has reached for the read of the query under `queryKey`, false until the first reach, and what
 *  each reach calls. A reach asks for that read (`requestQueryRead`), then marks it wanted, so a
 *  query the caller enables with `wanted` starts inside the reach's scope. */
export function useReadOnReach(queryKey: QueryKey): readonly [wanted: boolean, reach: () => void] {
  const client = useQueryClient();
  const [wanted, setWanted] = useState(false);
  const reach = () => {
    requestQueryRead(client, queryKey);
    setWanted(true);
  };
  return [wanted, reach];
}
