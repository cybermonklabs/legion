// A list view's body projected into the read the view replaces. The page's live socket holds a
// list view's body under a key of its own (`LiveSocket.subscribeList`, held with `listViewQuery`).
// After each frame, the projection lands that body in the read the view replaces - the agents
// roster's states, the Inbox's rows, the credential requests - as that read's own answer: it runs
// the read's fetch, whose function answers from the body and sends no request
// (`projectedReadQuery`).
// So a frame counts as a read of the read's key for everything that counts a fetch's success (the
// Inbox's `useInboxReads`, `keepAnswer` in `features/issue/issue-field-writes.ts`, the
// thread-seeding guard of `api/event-feed.ts`), and a write's read hold of the key
// (`holdBackReads`) keeps the frame out until the hold ends, as it keeps a fetch out. A writer's
// local patch of a row of the read stays until a frame that carries that row replaces it, and a
// frame that comes while a write holds the read back carries none. A process that refuses a list
// view - one of an older build that does not serve it (`INVALID_FRAME`), or Dispatch, which
// serves it but could not answer it - has the kind's fallback read its route once, into the read,
// for each run of refusals in a row, whatever their codes, and the read fails with the refusal
// from then until the view's next frame, holding the route's rows once they come: nothing keeps
// them current, and nothing asks for them again.
//
// A kind is a `LiveList`: its view, the keys of its body and of its read, how the read is made from
// the body's rows, and its fallback. A page holds the view while it observes `listViewQuery(list)`
// (`useListView`), and reads the read by `projectedReadQuery(list)`, which is the read's own
// options: live-owned (`meta.live`), so the event feed's refreshes pass it by, and never stale, so
// no focus or reconnect asks it again. The read outlives its view, so the rows it holds may be the
// answer of a view let go since: `useLiveAnswered` says whether they answer the view as held now,
// and `useLiveHoldAnswered` whether that view has answered since it was held, though a refusal
// since may have made that answer not current.
import type {
  AgentsLiveBody,
  AgentsLiveView,
  CredentialRequestsLiveBody,
  CredentialRequestsLiveView,
  InboxLiveBody,
  InboxLiveView,
} from "@legion/contracts";
import {
  hashKey,
  notifyManager,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  queryOptions,
  replaceEqualDeep,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { KEYS, ORDERS } from "../features/delivery/lib/applyDelta";
import type { DispatchApiClient } from "./client";
import { type LiveListHandlers, liveSocketFor } from "./live-socket";
import { LIVE } from "./queries";
import { readsHeldBack } from "./query-client";
import { readerOf, readInBackground } from "./read-purpose";

/** The list a list view sends its rows in, by its name in the body: an `agents` view's `agents`,
 *  a `credential_requests` view's `pending`, an `inbox` view's `asks`. */
export type LiveListName = "agents" | "pending" | "asks";

/** A row of list `L`. */
type RowOf<L extends LiveListName> = Parameters<(typeof KEYS)[L]>[0];

/** The body of the view that sends each list, by the list's name. */
interface ListBodies {
  readonly agents: AgentsLiveBody;
  readonly pending: CredentialRequestsLiveBody;
  readonly asks: InboxLiveBody;
}

/** The view that sends each list, by the list's name. */
interface ListViews {
  readonly agents: AgentsLiveView;
  readonly pending: CredentialRequestsLiveView;
  readonly asks: InboxLiveView;
}

/** One list kind: the view a page holds, the read the view replaces, and how one is made from the
 *  other. `R` is the read's data. */
export interface LiveList<L extends LiveListName, R> {
  readonly view: ListViews[L];
  /** The list the view sends its rows in, keyed (`KEYS`) and ordered (`ORDERS`) as Dispatch keys
   *  and orders it. */
  readonly list: L;
  /** The query the socket holds the view's body in, keyed `["live", <kind>, …]`. */
  readonly bodyQuery: { readonly queryKey: QueryKey };
  /** The read the view replaces, which each frame lands in. */
  readonly readQuery: { readonly queryKey: QueryKey };
  /** The read's data for `body`, whose rows, with each local patch the read still keeps, are
   *  `rows`, in Dispatch's order. */
  readonly toRead: (body: ListBodies[L], rows: RowOf<L>[]) => R;
  /** The rows the read's data `read` holds. */
  readonly rowsOf: (read: R) => readonly RowOf<L>[];
  /** Reads the route the view replaces, once, for the read, through `reader`, the client bound to
   *  the read's fetch (`readerOf`): the rows its failure holds after a refusal. */
  readonly fallback: (reader: DispatchApiClient) => Promise<R>;
  /** What each answer of the read runs inside, the view's and the route's alike, where the kind
   *  has one: the Inbox counts each as one of its reads for the threads its rows seed
   *  (`beginInboxFetch`, `features/inbox/ask-thread-freshness.ts`). */
  readonly answering?: (client: QueryClient, answer: () => Promise<R>) => Promise<R>;
  /** The place of a view that moves from one set to the next - a chunk of the sessions and roles
   *  a page draws - whose subscription of the next set takes the last one's over, with a resume of
   *  the rows it holds (`LiveSocket.subscribeList`). */
  readonly slot?: string;
}

/** What the projection keeps of one kind on one client. */
interface Projection {
  readonly handlers: LiveListHandlers;
  /** The frames the view has taken, and how many of them the read's last answer had taken up: a
   *  landing from the body, or a refusal's answer, which stands in for every frame before it. A
   *  landing whose answer was made before a later frame came lands again once it settles. */
  frames: number;
  landed: number;
  /** Each row a writer changed in the read by hand, by its key: `local` until a frame carries that
   *  row, and `carried` once one has, which the next landing replaces with the frame's. A frame
   *  that comes while a write holds the read back (`readsHeldBack`) carries no patch: Dispatch may
   *  have composed it before it took the write. */
  readonly patches: Map<string, "local" | "carried">;
  /** Each row as Dispatch last sent it into the read, by its key: what the read's last answer took
   *  from the view's body or the route, a row a writer has patched since keeping the one before.
   *  A writer that puts a row back as it was there - a refused write's rollback - patches nothing,
   *  so a frame held back while the write was out lands that row. */
  served: Map<string, unknown>;
  /** The read's data as of the last change of it heard, which a writer's patch is told apart
   *  from. */
  shown: unknown;
  /** Set by a refusal that begins a run, until the read's next answer reads the route or a frame
   *  ends the run. */
  fallbackDue: boolean;
  /** Ends the wait of a read's first answer for the view's snapshot when a refusal makes the route
   *  its answer. */
  refusal: { readonly promise: Promise<void>; readonly resolve: () => void };
  /** Why the view failed after it had answered - a retired build, say: the read's answer until the
   *  view's next frame or a refusal that makes the route its answer. */
  failure: Error | undefined;
  /** A refusal of the view, which no timer answers: from it until the view's next frame the read
   *  fails with it, holding the rows it held and then the route's rows its one route read brings,
   *  never as a success. That route read is the hold's answer. */
  refusedWith: Error | undefined;
  /** How many times the view was let go (its body left the cache), and that count as it stood
   *  when the read's last settled answer began: the two are equal while that answer is of the view
   *  as held now. */
  holds: number;
  answeredAt: number | undefined;
}

/** Each client's projections, by the hash of the read each lands in. */
const projections = new WeakMap<QueryClient, Map<string, Projection>>();

/** The answer state of each read in its view's current hold, by hash: absent until answered,
 *  `true` while current and `false` after refusal, with listeners told in TanStack's observer
 *  batch. */
class AnsweredReads {
  readonly #reads = new Map<string, boolean>();
  readonly #listeners = new Set<() => void>();

  readonly subscribe = (listener: () => void): (() => void) => {
    const told = notifyManager.batchCalls(listener);
    this.#listeners.add(told);
    return () => {
      this.#listeners.delete(told);
    };
  };

  get(readHash: string): boolean | undefined {
    return this.#reads.get(readHash);
  }

  /** Notes whether the read's answer is current, retaining an answered hold until `release`. */
  set(readHash: string, answered: boolean): void {
    const previous = this.#reads.get(readHash);
    if (previous === answered || (previous === undefined && !answered)) return;
    this.#reads.set(readHash, answered);
    for (const listener of this.#listeners) listener();
  }

  /** Notes that no answer the read holds is of its view as held now: the view was let go, or the
   *  read left the cache. */
  release(readHash: string): void {
    if (!this.#reads.delete(readHash)) return;
    for (const listener of this.#listeners) listener();
  }
}

const answeredReads = new WeakMap<QueryClient, AnsweredReads>();

function answeredOf(client: QueryClient): AnsweredReads {
  let reads = answeredReads.get(client);
  if (reads === undefined) {
    reads = new AnsweredReads();
    answeredReads.set(client, reads);
  }
  return reads;
}

/** The subscribe of a `useSyncExternalStore` reader that follows no change of its store: it adds
 *  no listener, so the reader reads the store's snapshot as it renders and no later change of the
 *  store is sent to it. React still compares the snapshot once the render commits, and draws the
 *  reader again where the store changed between the two. For a reader of no read, or one that
 *  holds its reads (`features/refs/reference-reads-held.ts`). */
export const followNothing = (): (() => void) => () => undefined;

/** Whether the read `queryKey` holds an answer of its view as it is held now: its last settled
 *  answer - a frame's landing, a failure of the view, or after a refusal the route's - came since
 *  the view was last subscribed, and the view is still held. The rows a view let go leaves in its
 *  read are no answer of the next hold, which reads false until its own first answer settles. A
 *  refusal answers its hold once its route read lands, in a read that fails, so not as current.
 *  False with no key, which adds no listener. `subscribed` false reads the answer as the caller
 *  renders and adds no listener, as a TanStack observer with `subscribed: false` reads its query:
 *  a reader that holds its reads takes the answer that stands when it is drawn, and no later
 *  answer is sent to it (`followNothing` says what React still checks at the commit). */
export function useLiveAnswered(
  queryKey: QueryKey | undefined,
  { subscribed = true }: { readonly subscribed?: boolean } = {}
): boolean {
  return useAnswerState(queryKey, subscribed) === true;
}

/** As `useLiveAnswered`, but stays true through a refusal (`Projection.refusedWith`) until the
 *  view is let go; false with no key, which adds no listener. */
export function useLiveHoldAnswered(queryKey: QueryKey | undefined): boolean {
  return useAnswerState(queryKey, true) !== undefined;
}

/** Whether the read `queryKey` holds an answer of its view as held now, as `useLiveAnswered`
 *  reads it, for a caller outside React that reads it once. */
export function liveAnswered(client: QueryClient, queryKey: QueryKey): boolean {
  return answeredOf(client).get(hashKey(queryKey)) === true;
}

/** What `list`'s read holds while a refusal of its view stands, once the one route read that
 *  refusal made has brought the route's rows into it: rows that answer the view as held now,
 *  though not as current. Undefined while no refusal stands, and while that route read is out or
 *  after it failed. */
export function refusedAnswer<L extends LiveListName, R>(
  client: QueryClient,
  list: LiveList<L, R>
): R | undefined {
  const refusal = projections.get(client)?.get(hashKey(list.readQuery.queryKey))?.refusedWith;
  return refusal !== undefined && routed.has(refusal)
    ? client.getQueryData<R>(list.readQuery.queryKey)
    : undefined;
}

/** The read `queryKey`'s answer state, followed while `subscribed` (`useLiveAnswered` says what a
 *  reader that is not reads). */
function useAnswerState(queryKey: QueryKey | undefined, subscribed: boolean): boolean | undefined {
  const reads = answeredOf(useQueryClient());
  const readHash = queryKey === undefined ? undefined : hashKey(queryKey);
  const answered = () => (readHash === undefined ? undefined : reads.get(readHash));
  return useSyncExternalStore(
    subscribed && readHash !== undefined ? reads.subscribe : followNothing,
    answered,
    answered
  );
}

/** The options of the query that holds `list`'s view: its first load subscribes the view over the
 *  page's one live socket, which writes the snapshot and every later frame into the cache and
 *  hands each to the projection. A page holds the view while it observes this query (`LIVE`:
 *  `gcTime` 0 lets the view go with its last observer). A first load Dispatch refused is not asked
 *  again, on a timer or as another observer mounts: one refused for another reason than its scope
 *  is sent again by the next socket, whose snapshot answers it, and one refused for its scope is
 *  not sent again (`LiveSocket.subscribeList`). */
export function listViewQuery<L extends LiveListName, R>(list: LiveList<L, R>) {
  return queryOptions({
    ...LIVE,
    queryKey: list.bodyQuery.queryKey,
    queryFn: (context) =>
      liveSocketFor(context.client).subscribeList(
        context.queryKey,
        list.view,
        projectionOf(context.client, list).handlers,
        list.slot
      ) as Promise<ListBodies[L]>,
    retry: false,
    retryOnMount: false,
  });
}

/** Holds `list`'s view while the calling component is mounted. The holder draws nothing of the
 *  view's body, which reaches the page through the read it is projected into
 *  (`projectedReadQuery`), so no frame renders it. */
export function useListView<L extends LiveListName, R>(list: LiveList<L, R>): void {
  useQuery({ ...listViewQuery(list), notifyOnChangeProps: [] });
}

/** The options of the read `list`'s view replaces, live-owned: its function answers from the
 *  view's body, subscribing the view where nothing holds it, and sends no request, so the event
 *  feed's refreshes pass it by (`meta.live`) and no focus or reconnect asks it again. It keeps
 *  TanStack's `gcTime`, unlike `LIVE`: the read outlives the view, which the next holder's
 *  snapshot brings up to date. A failed answer is asked again as its client's own rule says, but
 *  a refusal's failure never (`retryRead`). */
export function projectedReadQuery<L extends LiveListName, R>(list: LiveList<L, R>) {
  return queryOptions({
    meta: { live: true },
    queryKey: list.readQuery.queryKey,
    queryFn: async (context) => {
      try {
        return await (list.answering === undefined
          ? answer(context, list)
          : list.answering(context.client, () => answer(context, list)));
      } catch (error) {
        if (typeof error === "object" && error !== null) failedOn.set(error, context.client);
        throw error;
      }
    },
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: (failureCount, error) => retryRead(list.readQuery.queryKey, failureCount, error),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** The client whose projected read threw each failure, whose own rule `retryRead` follows. */
const failedOn = new WeakMap<object, QueryClient>();

/** The refusals of views (`Projection.refusedWith`), which no read asks again. */
const refusals = new WeakSet<object>();

/** The refusals whose one route read has brought its rows into their read (`answer`). */
const routed = new WeakSet<object>();

/** Whether a projected read under `queryKey` asks again after `error`, its `failureCount`-th
 *  failure in a row: never after a refusal's failure, which stands until the view's next frame, so
 *  the read settles as that failure at once; else as its client's own rule says, TanStack's three
 *  tries where it sets none. */
function retryRead(queryKey: QueryKey, failureCount: number, error: unknown): boolean {
  const failed = typeof error === "object" && error !== null ? error : undefined;
  if (failed !== undefined && refusals.has(failed)) return false;
  const client = failed === undefined ? undefined : failedOn.get(failed);
  const retry =
    client?.getQueryDefaults(queryKey).retry ?? client?.getDefaultOptions().queries?.retry;
  if (typeof retry === "function") return retry(failureCount, error as Error);
  if (typeof retry === "number") return failureCount < retry;
  return retry ?? failureCount < 3;
}

/** The read's answer: the view's body as the read, each local patch a frame has not carried kept,
 *  or the route's, where a refusal has made it due, or the view's failure while one stands. Each
 *  notes the hold it is of (`answeredAt`) and takes up every frame before it (`landed`) as it takes
 *  what it answers from: a landing or a failure then, and a route read as it is sent, so one a
 *  let-go view's refusal sent answers no later hold. While a refusal stands, the answer is that
 *  refusal, holding the read's rows: the route's, once its one route read brings them. */
async function answer<L extends LiveListName, R>(
  context: QueryFunctionContext,
  list: LiveList<L, R>
): Promise<R> {
  const { client } = context;
  const projection = projectionOf(client, list);
  if (projection.failure !== undefined) {
    projection.landed = projection.frames;
    projection.answeredAt = projection.holds;
    throw projection.failure;
  }
  if (projection.refusedWith !== undefined && !projection.fallbackDue) {
    projection.landed = projection.frames;
    projection.answeredAt = projection.holds;
    throw projection.refusedWith;
  }
  let body = client.getQueryData<ListBodies[L]>(list.bodyQuery.queryKey);
  if (body === undefined && !projection.fallbackDue) {
    // The view's first answer, which also subscribes it where nothing holds it yet, unless a
    // process refuses it first. A refusal of that first load is the hold's answer too.
    const first = await Promise.race([
      client.fetchQuery(listViewQuery(list)),
      projection.refusal.promise,
    ]).catch((error: unknown) => {
      projection.landed = projection.frames;
      projection.answeredAt = projection.holds;
      throw error;
    });
    // A delta may have followed the snapshot before this turn. A view nothing holds may be
    // collected (`gcTime` 0) before this turn, and its first answer is then the read's still.
    body = client.getQueryData<ListBodies[L]>(list.bodyQuery.queryKey) ?? first ?? undefined;
  }
  projection.answeredAt = projection.holds;
  if (projection.fallbackDue || body === undefined) {
    projection.fallbackDue = false;
    projection.landed = projection.frames;
    const hold = projection.holds;
    const route = await list.fallback(readerOf(context));
    const refused = projection.refusedWith;
    // A frame that came while the route was out ended the refusal, and lands after this answer
    // (`heard`); a view let go meanwhile leaves an answer of no later hold.
    if (refused === undefined) return route;
    // A refusal of a hold since is not answered by this hold's route rows: its own route read is
    // due, and lands once this answer settles (`heard`).
    if (projection.holds !== hold) throw refused;
    const read = client.getQueryCache().find({ exact: true, queryKey: list.readQuery.queryKey });
    read?.setState({ ...read.state, data: route, dataUpdatedAt: Date.now() });
    routed.add(refused);
    throw refused;
  }
  projection.landed = projection.frames;
  return landed(list, projection, body, client.getQueryData<R>(list.readQuery.queryKey));
}

/** The read for `body`: its rows in Dispatch's order, but for each row the read's own `current`
 *  holds as a writer patched it and no frame has carried since, which stays as patched - a row
 *  the writer took out stays out, and one it put in stays, in Dispatch's order among the rest.
 *  Each patch a frame carried goes. */
function landed<L extends LiveListName, R>(
  list: LiveList<L, R>,
  projection: Projection,
  body: ListBodies[L],
  current: R | undefined
): R {
  const rows = ((body as unknown as Record<L, RowOf<L>[] | null>)[list.list] ?? []) as RowOf<L>[];
  if (projection.patches.size === 0 || current === undefined) return list.toRead(body, rows);
  const key = KEYS[list.list] as (row: RowOf<L>) => string;
  const order = ORDERS[list.list] as (a: RowOf<L>, b: RowOf<L>) => number;
  const local = new Map(list.rowsOf(current).map((row) => [key(row), row]));
  const next: RowOf<L>[] = [];
  const sent = new Set<string>();
  for (const row of rows) {
    const id = key(row);
    sent.add(id);
    if (projection.patches.get(id) !== "local") {
      next.push(row);
      continue;
    }
    const patched = local.get(id);
    if (patched !== undefined) next.push(patched);
  }
  for (const [id, patched] of local) {
    if (sent.has(id) || projection.patches.get(id) !== "local") continue;
    const at = next.findIndex((row) => order(patched, row) < 0);
    next.splice(at === -1 ? next.length : at, 0, patched);
  }
  for (const [id, patch] of projection.patches) {
    if (patch === "carried") projection.patches.delete(id);
  }
  return list.toRead(body, next);
}

/** The projection of `list` on `client`, made at its first use: the handlers its view's
 *  subscription calls, and a watch of the read and of the view's body: of the read, which tells a
 *  writer's patches of it apart and lands again after a landing a later frame overtook; of the
 *  body, which says when the view is let go or fails (`viewChanged`). It lives while the cache
 *  holds its read or its view's body: once both have left - their last observers gone and
 *  collected, a sign-out's removal, a chunk of names the page holds no more - the watch ends and
 *  the next use makes a new one, so nothing a gone view or read left behind (a refusal's due route
 *  read, a patch) reaches a later one, and a page that draws ever new chunks keeps no watch per
 *  chunk it drew. A subscription of the view goes with its body, so no frame reaches a projection
 *  that ended. */
function projectionOf<L extends LiveListName, R>(
  client: QueryClient,
  list: LiveList<L, R>
): Projection {
  let byRead = projections.get(client);
  if (byRead === undefined) {
    byRead = new Map();
    projections.set(client, byRead);
  }
  const readHash = hashKey(list.readQuery.queryKey);
  const made = byRead.get(readHash);
  if (made !== undefined) return made;
  const key = KEYS[list.list] as (row: RowOf<L>) => string;
  const projection: Projection = {
    handlers: {
      readHash,
      onFrame: (frame) => {
        projection.frames += 1;
        // Dispatch took the view: the body is the read's answer again.
        projection.fallbackDue = false;
        projection.failure = undefined;
        projection.refusedWith = undefined;
        // Each patch whose row the frame carries - every row, for a snapshot - goes at the
        // landing, unless a write holds the read back: the frame may predate that write, and
        // would put back the row from before its press until Dispatch's next frame.
        if (!readsHeldBack(client, list.readQuery.queryKey)) {
          const changes = frame.type === "delta" ? frame.items[list.list] : undefined;
          const ids =
            frame.type === "snapshot"
              ? [...projection.patches.keys()]
              : [...((changes?.upsert ?? []) as RowOf<L>[]).map(key), ...(changes?.remove ?? [])];
          for (const id of ids) {
            if (projection.patches.has(id)) projection.patches.set(id, "carried");
          }
        }
        land(client, list);
      },
      onRefused: (failure) => {
        projection.fallbackDue = true;
        projection.failure = undefined;
        projection.refusedWith = failure;
        projection.refusal.resolve();
        projection.refusal = Promise.withResolvers<void>();
        // Mark an answered hold's answer not current without releasing it; leave an unanswered
        // hold absent.
        refusals.add(failure);
        answeredOf(client).set(readHash, false);
        const read = client
          .getQueryCache()
          .find({ exact: true, queryKey: list.readQuery.queryKey });
        if (read !== undefined && read.state.data !== undefined) {
          read.setState({
            ...read.state,
            error: failure,
            errorUpdateCount: read.state.errorUpdateCount + 1,
            errorUpdatedAt: Date.now(),
            fetchFailureReason: failure,
            status: "error",
          });
        }
        land(client, list);
      },
      projectedRows: () => {
        const read = client.getQueryData<R>(list.readQuery.queryKey);
        return read === undefined ? 0 : list.rowsOf(read).length;
      },
    },
    frames: 0,
    landed: 0,
    patches: new Map(),
    served: new Map(),
    shown: client.getQueryData(list.readQuery.queryKey),
    fallbackDue: false,
    refusal: Promise.withResolvers<void>(),
    failure: undefined,
    refusedWith: undefined,
    holds: 0,
    answeredAt: undefined,
  };
  byRead.set(readHash, projection);
  const cache = client.getQueryCache();
  const bodyHash = hashKey(list.bodyQuery.queryKey);
  const stop = cache.subscribe((event) => {
    if (
      event.type === "removed" &&
      (event.query.queryHash === readHash || event.query.queryHash === bodyHash) &&
      cache.get(readHash) === undefined &&
      cache.get(bodyHash) === undefined
    ) {
      stop();
      const held = projections.get(client);
      if (held?.get(readHash) === projection) held.delete(readHash);
      answeredOf(client).release(readHash);
      return;
    }
    if (event.query.queryHash === bodyHash) viewChanged(client, list, projection, readHash, event);
    else heard(client, list, projection, readHash, event);
  });
  return projection;
}

/** One change of the query that holds `list`'s view. Its removal lets the view go: the read's
 *  last answer is no answer of a later hold, and nothing this hold left due - a refusal's route
 *  read, a failure - reaches one. The cache also reports the removal of a query it no longer
 *  holds, one a render built and `gcTime` 0 collected before its observer took the query built
 *  in its place (`LiveSocket`'s cache watch says so too): while the cache holds a body under the
 *  key, the view is held, and that removal lets nothing go. A view that has answered and then
 *  fails - a retired build, say, keeping its body - fails the read with that failure until its
 *  next frame (`answer`). A refusal of the view reaches the read through `onRefused`. */
function viewChanged<L extends LiveListName, R>(
  client: QueryClient,
  list: LiveList<L, R>,
  projection: Projection,
  readHash: string,
  event: QueryCacheNotifyEvent
): void {
  if (event.type === "removed") {
    if (client.getQueryCache().get(event.query.queryHash) !== undefined) return;
    projection.holds += 1;
    projection.fallbackDue = false;
    projection.failure = undefined;
    projection.refusedWith = undefined;
    answeredOf(client).release(readHash);
    return;
  }
  if (event.type !== "updated") return;
  const { data, error, status } = event.query.state;
  if (status !== "error" || data === undefined || error === null) return;
  if (error === projection.failure || projection.refusedWith !== undefined) return;
  projection.failure = error;
  projection.frames += 1;
  land(client, list);
}

/** Lands the view's body in the read as its answer (`answer`): the read's own fetch, which a read
 *  hold of its key holds back. A read nothing has made yet takes the body at its first answer; a
 *  fetch of it already out answers from the body as it stands when its function runs, or, made
 *  before this frame, is followed by another once it settles (`heard`). */
function land<L extends LiveListName, R>(client: QueryClient, list: LiveList<L, R>): void {
  const read = client.getQueryCache().find({ exact: true, queryKey: list.readQuery.queryKey });
  if (read === undefined || read.state.fetchStatus !== "idle") return;
  // A landing is no person's read: the route read a refusal makes due is sent as a background one.
  void readInBackground(client, () =>
    client.fetchQuery({ ...projectedReadQuery(list), staleTime: 0 })
  ).catch(() => undefined);
}

/** One change of `client`'s cache, for the read `list` lands in: a writer's patch of it notes each
 *  row it changed, took out or put in; an answer of it says whether it answers the view as held
 *  now (`useLiveAnswered`); and a fetch of it that settled before a later frame, a due fallback
 *  or a failure of the view could reach it is followed by a landing, while the view is held. */
function heard<L extends LiveListName, R>(
  client: QueryClient,
  list: LiveList<L, R>,
  projection: Projection,
  readHash: string,
  event: QueryCacheNotifyEvent
): void {
  if (event.query.queryHash !== readHash) return;
  if (event.type === "removed") {
    projection.patches.clear();
    projection.served = new Map();
    projection.shown = undefined;
    // A removal of a query the cache no longer holds leaves the read it holds as it answered.
    if (client.getQueryCache().get(readHash) === undefined) answeredOf(client).release(readHash);
    return;
  }
  if (event.type !== "updated") return;
  if (
    event.action.type === "error" ||
    (event.action.type === "success" && event.action.manual !== true)
  ) {
    answeredOf(client).set(readHash, projection.answeredAt === projection.holds);
  }
  const data = event.query.state.data as R | undefined;
  const key = KEYS[list.list] as (row: RowOf<L>) => string;
  if (event.action.type === "success" && event.action.manual === true) {
    const before = projection.shown as R | undefined;
    const held = new Map(
      (before === undefined ? [] : list.rowsOf(before)).map((row) => [key(row), row])
    );
    // A row put back as Dispatch last sent it, or one taken out that Dispatch never sent, is the
    // writer's patch undone; any other change is a patch.
    const patched = (id: string, row: RowOf<L> | undefined) => {
      const served = projection.served.get(id);
      const undone =
        row === undefined
          ? served === undefined
          : served !== undefined && (served === row || replaceEqualDeep(served, row) === served);
      if (undone) projection.patches.delete(id);
      else projection.patches.set(id, "local");
    };
    for (const row of data === undefined ? [] : list.rowsOf(data)) {
      const id = key(row);
      if (held.get(id) !== row) patched(id, row);
      held.delete(id);
    }
    for (const id of held.keys()) patched(id, undefined);
  } else if (event.action.type === "success" || event.action.type === "error") {
    // An answer of the read, a failed one keeping its rows: each row it took from Dispatch is what
    // Dispatch last sent, and a patched row keeps what Dispatch sent before the patch.
    const served = new Map<string, unknown>();
    for (const row of data === undefined ? [] : list.rowsOf(data)) {
      const id = key(row);
      served.set(id, projection.patches.get(id) === "local" ? projection.served.get(id) : row);
    }
    for (const [id, patch] of projection.patches) {
      if (patch === "local" && !served.has(id) && projection.served.has(id)) {
        served.set(id, projection.served.get(id));
      }
    }
    projection.served = served;
  }
  projection.shown = data;
  // A landing follows a fetch that settled while a frame or a failure of the view was still to
  // land (`landed` short of `frames`), which lands the view's body, or while a refusal's route read
  // was due (`fallbackDue`), which needs only the view held: its body's query in the cache,
  // answered or not, as a refused first load leaves it. Every answer takes up each frame before
  // it, and one that finds a route read due makes that read (`answer`), so the landing leaves
  // neither due, and none follows it until a frame or a refusal comes. A let-go view's body has
  // left the cache: no landing follows for it.
  if (event.query.state.fetchStatus !== "idle") return;
  const viewQuery = client.getQueryCache().find({ exact: true, queryKey: list.bodyQuery.queryKey });
  if (
    (projection.landed < projection.frames && viewQuery?.state.data !== undefined) ||
    (projection.fallbackDue && viewQuery !== undefined)
  ) {
    queueMicrotask(() => land(client, list));
  }
}
