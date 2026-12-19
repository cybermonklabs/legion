// The page's one live socket: one websocket to `GET /ws/live` per query client, over which every
// live subscription of the page runs. The Delivery and Pipeline pages' live-owned queries
// (`meta.live`, `api/queries.ts`'s three delivery reads) subscribe to their views:
// Dispatch answers each with a snapshot, the matching GET route's body, and from then on sends only
// what changed, and this client writes both into the query cache with `setQueryData`, so the page
// renders them as any read. A list view - the agents roster, the reader's own credential requests
// or Inbox (`subscribeList`) - is answered in the same frames under a key of its own,
// and each frame is handed to its kind's projection (`api/live-list-projection.ts`), which writes
// the read the view replaces. A scoped `agents` view whose set changed moves to the new set with a
// resume of the rows it holds, under a sub of its own (`subscribeList`'s `slot`), and one let go
// while nothing holds it - a view of every session names the page's sessions meanwhile - resumes
// from the cursor it left when it is held again. The event feed (`subscribeEvents`) and each
// agent live view
// (`subscribeAgent`) ride the same socket with handlers of their own. Nothing here reads on a
// timer: a lost socket reconnects and resumes every subscription, a delivery or list view from the
// last frame it applied with the revisions it holds and the event feed from the last event it
// applied, and Dispatch answers what changed since. A tab hidden 15 s lets its list views go and
// resumes them when it shows. A process of an older build that refuses a list view
// (`INVALID_FRAME`) keeps the socket and every other subscription on it, and the view, its route
// read once, waits for the next socket. Dispatch rotates every socket once it reaches its age,
// or, behind Identity-Aware Proxy, once the assertion its upgrade carried expires (close 4001); the
// page reopens at once, with a fresh assertion, and shows nothing of it. The socket's address names
// the page's build, its browser and its tab, since a browser sets no header on a websocket, and
// Dispatch closes the socket of a retired build with 4002: the page stops reconnecting and asks
// the shell for a reload.

import type {
  AgentStreamResponder,
  AgentsLiveBody,
  AgentsLiveView,
  CredentialRequestsLiveBody,
  CredentialRequestsLiveView,
  InboxLiveBody,
  InboxLiveView,
} from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { LIVE_SOCKET_BUILD_RETIRED_CLOSE } from "@legion/contracts/dispatch-api-limits";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useSyncExternalStore } from "react";

import { applyDelta, applyRevs } from "../features/delivery/lib/applyDelta";
import type { DeliveryFreshness } from "../features/delivery/lib/freshness";
import type { SocketRoundTrip } from "../lib/timing-contract";
import { type BackgroundAdmission, backgroundAdmission } from "./background-admission";
import { ApiError } from "./client";
import { requireBuildReload } from "./event-compatibility";
import { askSignInAgain } from "./query-client";
import { reachable, unreachable } from "./reachability";
import { readInBackground } from "./read-purpose";
import { webSocketParameters } from "./request-context";
import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveResume,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  LiveAgentFrame,
  LiveClientFrame,
  LiveEnded,
  LiveError,
  LiveServerFrame,
  LiveSubscribe,
} from "./types";

/** A socket that has carried no frame for this long, three of the server's 15 s heartbeats
 *  (`StreamHeartbeat`), is replaced. Any frame counts, `heartbeat` included: a browser never shows
 *  the page the socket's own pings. */
export const LIVE_SOCKET_SILENT_MS = 45_000;

/** Reconnecting this long reads as stuck: the page says live updates are not reaching it. */
export const LIVE_SOCKET_STUCK_MS = 120_000;

/** The window the first reconnect after a dropped connection is spread over: uniformly in
 *  [0, 2 s), a mean of 1 s. A Dispatch restart or roll drops every tab at the same moment;
 *  spread, their reconnects and the refreshes that follow each one reach the new process over two
 *  seconds instead of in one burst. */
export const RECONNECT_SPREAD_MS = 2_000;
const BASE_RECONNECT_DELAY_MS = 1_000;
const MAX_RECONNECT_DELAY_MS = 30_000;

/**
 * The wait before reconnect attempt `attempt` (0 for the first after a connection was lost).
 * Attempt 0 is spread over `RECONNECT_SPREAD_MS`. Each later attempt backs off exponentially
 * with equal jitter: half of `d = min(1 s × 2^attempt, 30 s)` plus a random share of the other
 * half, so tabs whose first try failed together stay spread without any waiting less than d/2.
 */
export function reconnectDelayMs(attempt: number, random: () => number = Math.random): number {
  if (attempt === 0) {
    return random() * RECONNECT_SPREAD_MS;
  }
  const ceiling = Math.min(BASE_RECONNECT_DELAY_MS * 2 ** attempt, MAX_RECONNECT_DELAY_MS);
  return ceiling / 2 + random() * (ceiling / 2);
}

/** How often the socket is checked for silence, from its creation until the page lets it go. */
const SILENCE_CHECK_MS = 15_000;
/** A lost sign-in is checked at most this often, however often the socket fails. */
const SIGN_IN_CHECK_MS = 30_000;
/** Dispatch closes every socket with this code when it shuts down: the page reconnects within the
 *  first attempt's spread (`reconnectDelayMs(0)`), whatever backoff earlier failures built. */
const SERVICE_RESTART = 1012;
/** Dispatch closes a socket with this code once its caller no longer resolves (signed out). */
const CALLER_GONE = 1008;
/** The code the page closes a socket with before it opens another: a silent one, or one whose
 *  process refused a frame of a subscription the page holds that is no list view. */
const REPLACED = 4000;
/** How long a tab stays hidden before it lets its list views go: the 15 s poll the views replace,
 *  after which a hidden tab sent no poll either. A tab hidden for a moment keeps its views and pays
 *  no resume. */
const LIST_HIDDEN_MS = 15_000;

/** The status the matching GET route answers each error frame's code with, so the page's error
 *  handling (`isDeliveryNotConfigured`, the shared retry policy) reads a live refusal as it read
 *  the route's. Any other code is the server's own failure. */
const ERROR_STATUS: Readonly<Partial<Record<string, number>>> = {
  BUILD_RETIRED: 410,
  DELIVERY_NOT_CONFIGURED: 404,
  INVALID_FRAME: 400,
  INVALID_QUERY: 400,
  OAUTH_SCOPE_REQUIRED: 403,
};

/** What Dispatch's refusal `frame` fails a subscription's read with: the `ApiError` the matching
 *  GET route answers its code with. */
function refusal(frame: LiveError): ApiError {
  return new ApiError(ERROR_STATUS[frame.code] ?? 500, { code: frame.code, error: frame.message });
}

/** What each subscription of a page whose build Dispatch retired (`LIVE_SOCKET_BUILD_RETIRED_CLOSE`)
 *  fails with, as Dispatch's refusal of it would read: no socket carries it again until the page
 *  reloads. */
const BUILD_RETIRED: LiveError = {
  type: "error",
  code: "BUILD_RETIRED",
  message: "This page runs a version of Dispatch that is retired: reload it to receive updates",
};

export type LiveSocketConnection = "connecting" | "open" | "reconnecting" | "closed";

/** The freshness row's verdict as Dispatch last sent it in a `freshness` frame, which it sends to
 *  every subscriber when the verdict changes and to a subscription right after its first answer:
 *  the freshness object and the sources past their threshold. */
export interface DeliveryLiveVerdict {
  readonly freshness: DeliveryFreshness;
  readonly stale: readonly string[];
}

export interface LiveSocketState {
  /** `connecting` while the first socket since nothing was subscribed opens, `open` while a socket
   *  is connected and while it is replaced after Dispatch rotated it (4001), `reconnecting` from
   *  any other loss, a failed first handshake included, until the next open, `closed` while
   *  nothing is subscribed. */
  readonly state: LiveSocketConnection;
  /** While reconnecting, when the socket was lost (epoch milliseconds); otherwise null. */
  readonly since: number | null;
  /** True once the state has been `reconnecting` for `LIVE_SOCKET_STUCK_MS`; false again at the
   *  next open. */
  readonly stuck: boolean;
  /** True from the open of a socket that follows a loss (`reconnecting`) until each list
   *  subscription that holds rows from before the loss has, on a socket opened since, its first
   *  frame or a refusal, or is let go: dropped, or let go by the hidden tab. A handshake answers no
   *  read, so until then those rows are not known to be current. A list that had not answered
   *  before the loss waits for nothing, nor does the tab's resume of a view it let go while hidden;
   *  one that takes over a cursor from before the loss that no answer has come for waits in its
   *  place (`rowsUnconfirmed`). The pill reads it beside `state` (`useLiveSocketPill`); false
   *  unless `state` is `open`. */
  readonly resuming: boolean;
  /** When the newest change the page applied was recorded (a snapshot's or delta's `changed_at`);
   *  null before any, or while Dispatch's change log is empty. */
  readonly changedAt: string | null;
  readonly verdict: DeliveryLiveVerdict | null;
}

/** The event feed's side of its subscription. */
export interface EventsHandlers {
  /** The decimal id of the last event the page applied, or null: the subscription resumes after
   *  it. Read each time the subscription is sent. */
  since(): string | null;
  /** The subscription's `events_start`: the id it starts after, which the feed adopts as its
   *  cursor when it holds none. `afterGap` is false on its first start and after a 4001; true when
   *  events may have been missed since it last started - its socket was lost, a failed attempt
   *  before the first open included, or Dispatch ended or refused it - however many sends it took
   *  to start again, so a gap is reported once. `replayComplete` is the start's `replay_complete`:
   *  Dispatch replays every event after the resume it was sent, so the gap, if any, lost nothing
   *  that the replay does not carry. */
  onStart(since: string, afterGap: boolean, replayComplete: boolean): void;
  onEvent(id: string, event: unknown): void;
}

interface MeasuredSocketRoundTrip extends SocketRoundTrip {
  record(roundTripMs: number | undefined): void;
  end(): void;
}

function createSocketRoundTrip(): MeasuredSocketRoundTrip {
  let latest: number | undefined;
  let ended = false;
  const waiting = new Set<(roundTripMs: number | undefined) => void>();
  const finish = (roundTripMs: number | undefined) => {
    for (const done of waiting) {
      waiting.delete(done);
      done(roundTripMs);
    }
  };
  return {
    latest: () => latest,
    waitForFirst(done: (roundTripMs: number | undefined) => void) {
      if (ended || latest !== undefined) {
        done(ended ? undefined : latest);
        return () => {};
      }
      waiting.add(done);
      return () => {
        waiting.delete(done);
      };
    },
    record(roundTripMs: number | undefined) {
      if (ended || roundTripMs === undefined) return;
      latest = roundTripMs;
      finish(roundTripMs);
    },
    end() {
      ended = true;
      finish(undefined);
    },
  };
}

/** An agent live view's side of its subscription. */
export interface AgentHandlers {
  onResponder(data: AgentStreamResponder): void;
  /** The session's replay, as the session published it: Dispatch relays it unread
   *  (`LiveAgentFrame`), so the handler checks it before it renders it. */
  onReplay(data: unknown): void;
  /** One frame the session published, unread by Dispatch as a replay is. */
  onFrame(data: unknown, receivedAt: number, roundTrip: SocketRoundTrip): void;
  /** Dispatch ended this subscription (`LiveEnded`): the relay fell behind or dropped the view.
   *  Told before the page sends the subscription again, which it does at once; the view's
   *  connection to the session has ended, and it rebuilds from the new subscription's replay. */
  onEnded(reason: LiveEnded["reason"]): void;
  /** An error frame for this subscription. Terminal: the page drops the subscription and never
   *  sends it again. */
  onUnavailable(code: string, message: string): void;
}

/** A list view: the agents roster, the reader's own credential requests or Inbox.
 *  Dispatch answers it in a delivery view's frames, and the page resumes it as one, but its `seq`
 *  counts its own subscription's frames and it reads no change log. */
export type LiveListView = AgentsLiveView | CredentialRequestsLiveView | InboxLiveView;
/** A list view's body. */
export type LiveListBody = AgentsLiveBody | CredentialRequestsLiveBody | InboxLiveBody;

/** The name the socket reports a list view under (`window.__dispatchLiveViews.listViews`): its
 *  kind, and for an `agents` view its scope - `all`, or the states read's query it names - with
 *  `seen` after it where it names that. */
export function listViewName(view: LiveListView): string {
  if (view.kind !== "agents") return view.kind;
  const scope = "all" in view ? "all" : view.query;
  return view.seen === true ? `agents ${scope} seen` : `agents ${scope}`;
}

/** A list view's side of its subscription: its kind's projection (`api/live-list-projection.ts`),
 *  which writes the read the view replaces. */
export interface LiveListHandlers {
  /** The hash of the read the view's body is projected into. */
  readonly readHash: string;
  /** Each snapshot and delta the subscription takes, once the body it leaves is written under the
   *  subscription's key. */
  onFrame(frame: DeliveryLiveSnapshot | DeliveryLiveDelta): void;
  /** A process refused the subscription - one of an older build does not serve the view
   *  (`INVALID_FRAME`), or Dispatch serves the view but could not answer it - told once for each
   *  run of refusals in a row, whatever their codes. The kind reads the route the view replaces
   *  into the read, once, and from now until the view's next frame the read fails with `failure`,
   *  holding its rows and then the route's, which no answer keeps current. Told before the view's
   *  own body fails (`failView`). */
  onRefused(failure: Error): void;
  /** How many rows the read the body is projected into holds now. */
  projectedRows(): number;
}

/** What the socket reports of one list subscription for a browser check, numbers alone
 *  (`window.__dispatchLiveViews.listViews`, by the view's kind and scope, `listViewName`). */
export interface LiveListViewReport {
  /** The `seq` of the last frame it took; 0 before its snapshot. */
  readonly seq: number;
  /** How many rows its body holds. */
  readonly rows: number;
  /** How many rows the read its body is projected into holds. */
  readonly projected: number;
}

export interface LiveSocket {
  /** Subscribes `queryKey`'s query to the delivery `view`, replacing any subscription it held.
   *  Resolves with the snapshot's body, which is also written to the cache; every later change is
   *  written there. */
  subscribe(queryKey: QueryKey, view: DeliveryLiveView): Promise<DeliveryLiveBody>;
  /** Subscribes `queryKey`'s query to the list `view`, replacing any subscription it held, and
   *  hands each frame of it to `handlers` once the body it leaves is written there. Resolves with
   *  the snapshot's body. A view Dispatch refused for a scope the credential lacks
   *  (`OAUTH_SCOPE_REQUIRED`) is refused again at once, and nothing is sent. Where `slot` names a
   *  subscription of another key - a scoped `agents` view whose set changed - the new one takes
   *  over its `seq`, its revisions and its body: it is sent with that resume, the old one is
   *  unsubscribed after it, and each frame of the old one that comes later is dropped; it resolves
   *  with the body the resume's delta leaves. Where the slot holds no subscription, the one let go
   *  there last left its cursor, and the new one resumes from it. */
  subscribeList(
    queryKey: QueryKey,
    view: LiveListView,
    handlers: LiveListHandlers,
    slot?: string
  ): Promise<LiveListBody>;
  /** Subscribes the event feed; returns the unsubscribe. */
  subscribeEvents(handlers: EventsHandlers): () => void;
  /** Subscribes session `sessionId`'s agent stream; returns the unsubscribe. */
  subscribeAgent(sessionId: string, handlers: AgentHandlers): () => void;
  state(): LiveSocketState;
  /** Whether the event feed is up: the socket open, and an events subscription on it started by
   *  Dispatch (`events_start`) since the page last sent it, with no send of it waiting. Dispatch
   *  that refuses a feed it started holds no subscription, and the page sends the feed again only
   *  after a backoff: the feed is down from the refusal until Dispatch starts that send. Dispatch
   *  that cannot start the feed - its database not answering - ends each send a second later with
   *  the socket still open: the feed is down from each send until its start, and while the page
   *  waits out its backoff. */
  eventsUp(): boolean;
  /** Calls `listener` with `state()` whenever it changes; returns the unsubscribe. */
  onState(listener: (state: LiveSocketState) => void): () => void;
  /** Ends every subscription and the socket. */
  close(): void;
}

/** A first load's promise and the two functions that settle it. */
interface PendingLoad {
  readonly promise: Promise<DeliveryLiveBody>;
  readonly resolve: (body: DeliveryLiveBody) => void;
  readonly reject: (reason: unknown) => void;
}

interface DeliverySubscription {
  readonly kind: "delivery";
  readonly id: string;
  readonly hash: string;
  readonly queryKey: QueryKey;
  readonly view: DeliveryLiveView;
  /** The last change applied, and what the page holds, once a snapshot arrived. */
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  /** The first load's promise, until the snapshot or an error frame settles it. */
  pending: PendingLoad | null;
}

interface EventsSubscription {
  readonly kind: "events";
  readonly id: string;
  readonly handlers: EventsHandlers;
  /** Set when events may have been missed since the subscription last started: its socket was
   *  lost, or Dispatch ended or refused it. Cleared by the next `events_start`, which reports it
   *  (`onStart`). */
  gap: boolean;
  /** Whether Dispatch started it (`events_start`) since it was last sent. An `ended` that follows
   *  a start is sent again at once; one with no start since the send waits out the backoff a
   *  refusal does. */
  started: boolean;
  /** Dispatch's refusals of it, and its ends with no start between them, in a row since it last
   *  started: the backoff of its next send. */
  refusals: number;
  /** Cancels the send a refusal or an end scheduled, while one waits. */
  cancelRetry: (() => void) | undefined;
}

interface AgentSubscription {
  readonly kind: "agent";
  readonly id: string;
  readonly sessionId: string;
  readonly handlers: AgentHandlers;
}

interface ListSubscription {
  readonly kind: "list";
  /** Its sub on the socket: a new one each time the tab shows after it let the view go, so a frame
   *  of the subscription it let go is told apart. */
  id: string;
  readonly hash: string;
  readonly queryKey: QueryKey;
  readonly view: LiveListView;
  readonly handlers: LiveListHandlers;
  /** The last frame it took, by its own count, and what the page holds, once a snapshot arrived. */
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  /** The first load's promise, until the snapshot or an error frame settles it. */
  pending: PendingLoad | null;
  /** Let go while the tab is hidden (`LIST_HIDDEN_MS`): Dispatch holds it no more, and it keeps
   *  its seq, revs and body for the subscribe that resumes it when the tab shows. */
  asleep: boolean;
  /** Whether it is in a run of refusals: a process refused it, on this socket or an earlier one,
   *  whatever the code, since Dispatch last took it. */
  refused: boolean;
  /** The socket a process of an older build last refused it on, until a frame of it comes: that
   *  socket never carries it again - neither a resend nor the tab's resume sends it there - and the
   *  next socket does. */
  refusedOn: WebSocket | null;
  /** The place of a scoped `agents` view among the page's chunks, which a subscription of the
   *  chunk's next set takes over (`subscribeList`'s `slot`); undefined for every other view. */
  readonly slot: string | undefined;
  /** The body of the subscription it took over, or of the cursor it resumed from (`ParkedList`),
   *  which its resume's delta applies to before its key holds a body of its own; undefined once
   *  that delta lands, or where it resumed nothing. */
  resumeBody: DeliveryLiveBody | undefined;
  /** How many sockets had opened after a lost one (`reopens`) when a frame or a refusal of it last
   *  came, or when the tab woke it; before either, the count of the cursor it took over
   *  (`ParkedList`), or the count at its subscribe where it took none. Below the socket's count,
   *  the rows of its cursor are from before the latest loss, and no answer has come for them since
   *  (`rowsUnconfirmed`). */
  answeredIn: number;
}

/** What a slot's list subscription held when it was let go, or taken over by the slot's next
 *  subscription (`subscribeList`): the seq of its last frame, its revisions and the body they
 *  describe, which the slot's next subscription resumes from, with the count of reopens at its last
 *  answer (`ListSubscription.answeredIn`), and the hash of the read that body is projected into,
 *  whose removal from the cache (a sign-out, a clear) drops it. */
interface ParkedList {
  readonly seq: string;
  readonly revs: DeliveryLiveRevs;
  readonly body: DeliveryLiveBody;
  readonly answeredIn: number;
  readonly readHash: string;
}

type Subscription =
  | DeliverySubscription
  | ListSubscription
  | EventsSubscription
  | AgentSubscription;

/** A subscription Dispatch answers with snapshots and deltas of a body. */
type ViewSubscription = DeliverySubscription | ListSubscription;

/** The live route on this page's own origin, as the document socket builds its own, naming the
 *  page's build, its browser and its tab (`webSocketParameters`), read anew for each socket the
 *  page opens, a reconnect's included. */
function liveSocketUrl(): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}/ws/live?${new URLSearchParams(webSocketParameters())}`;
}

/** `fn` after `ms`, and the function that cancels it. */
function after(ms: number, fn: () => void): () => void {
  const handle = setTimeout(fn, ms);
  return () => clearTimeout(handle);
}

/** The wait before an events subscription Dispatch refused or ended unstarted is sent again, the
 *  `refusals`-th in a row: 1 s doubling to 30 s, give or take a quarter, so pages Dispatch refused
 *  together do not all ask again at the same moment. The socket is still open, so this is not a
 *  reconnect and keeps no first-attempt spread. */
function resubscribeDelayMs(refusals: number): number {
  const ceiling = Math.min(BASE_RECONNECT_DELAY_MS * 2 ** refusals, MAX_RECONNECT_DELAY_MS);
  return ceiling * (0.75 + Math.random() * 0.5);
}

/** The resume a delivery or list view is sent with: the seq and revisions of the last frame it
 *  took, once a snapshot arrived, which Dispatch answers with one delta of what changed; none
 *  before, which Dispatch answers with a snapshot. */
function viewResume(sub: ViewSubscription): { readonly resume?: DeliveryLiveResume } {
  return sub.seq === null || sub.revs === null ? {} : { resume: { seq: sub.seq, revs: sub.revs } };
}

export function createLiveSocket(queryClient: QueryClient): LiveSocket {
  const cache = queryClient.getQueryCache();
  const subs = new Map<string, Subscription>();
  const byHash = new Map<string, ViewSubscription>();
  const listeners = new Set<(state: LiveSocketState) => void>();
  let roundTrip: MeasuredSocketRoundTrip | undefined;
  let current: LiveSocketState = {
    state: "closed",
    since: null,
    stuck: false,
    resuming: false,
    changedAt: null,
    verdict: null,
  };
  let changedSeq: bigint | null = null;
  let socket: WebSocket | null = null;
  let isOpen = false;
  let cancelReconnect: (() => void) | undefined;
  let stopSilenceCheck: (() => void) | undefined;
  let cancelStuck: (() => void) | undefined;
  let idleClose = false;
  // Set once Dispatch closed a socket because the page's build is retired: every later socket would
  // be closed the same way, so none opens.
  let retired = false;
  let attempt = 0;
  let lastFrameAt = 0;
  let signInCheckedAt = Number.NEGATIVE_INFINITY;
  let nextId = 0;
  // The tab hidden: what lets its list views go once `LIST_HIDDEN_MS` has passed, while it waits.
  let cancelListSleep: (() => void) | undefined;
  // Set once the tab has let its list views go, until it shows.
  let listsAsleep = false;
  // How many sockets have opened after a lost one (`reconnecting`): a list subscription last
  // answered before the latest such open holds rows from before the loss that no answer has come
  // for since (`rowsUnconfirmed`).
  let reopens = 0;
  // The list views Dispatch refused for a scope the credential lacks, by the view's hash, with the
  // refusal: no socket carries one again, and a later subscribe of it fails at once.
  const scopeRefused = new Map<string, LiveError>();
  // The hashes of the reads the list subscriptions are projected into: a change of one is
  // reported (`reportListViews`).
  const projectedReads = new Set<string>();
  // The list subscription of each slot (`subscribeList`), and those whose last observer left in
  // this task: a subscription of the slot's next set takes one over before it is let go.
  const slots = new Map<string, ListSubscription>();
  const leaving = new Set<ListSubscription>();
  // The cursor a slot's subscription left when its last observer let it go with none taking it
  // over - a view of every session names the page's sessions meanwhile, or a route change's
  // readers mount after the last ones went - so the slot's next subscription resumes the rows it
  // held, and Dispatch answers one delta of what changed. One per slot, so as many as the page's
  // chunks; gone with the socket, or once the read its rows are projected into leaves the cache.
  const parked = new Map<string, ParkedList>();

  const update = (next: Partial<LiveSocketState>) => {
    current = { ...current, ...next };
    for (const listener of listeners) listener(current);
  };

  /** Whether a list subscription holds rows from before the socket was lost that no answer has
   *  come for since. Such a one holds a cursor, the seq and revisions its resume is sent with
   *  (`viewResume`), which only a frame gives it - its own, or one of the subscription whose cursor
   *  it took over - so the rows its read holds came from that frame; and no frame or refusal of it
   *  has come since the latest open that followed a loss (`answeredIn`). One with no cursor has
   *  taken no frame, so its read holds no rows of its own yet; one the hidden tab let go is not
   *  sent, so nothing answers it until the tab shows. */
  const rowsUnconfirmed = (): boolean => {
    for (const sub of subs.values()) {
      if (sub.kind !== "list" || sub.asleep || sub.seq === null || sub.revs === null) continue;
      if (sub.answeredIn < reopens) return true;
    }
    return false;
  };

  /** Moves `resuming` to whether the state is `open` and `rowsUnconfirmed`: called after each frame
   *  or refusal of a list and each list let go, which can end the wait, and each list added, which
   *  can bring a cursor from before the loss. */
  const noteResuming = () => {
    const resuming = current.state === "open" && rowsUnconfirmed();
    if (resuming !== current.resuming) update({ resuming });
  };

  const send = (frame: LiveClientFrame) => {
    if (socket !== null && isOpen) socket.send(JSON.stringify(frame));
  };

  const subscribeFrame = (sub: Subscription): LiveSubscribe => {
    switch (sub.kind) {
      // `LiveSubscribe` pairs each view kind with its own resume, so a delivery view's subscribe
      // and a list view's are frames of two kinds, which take the one cursor (`viewResume`).
      case "delivery":
        return { type: "subscribe", sub: sub.id, view: sub.view, ...viewResume(sub) };
      case "list":
        return { type: "subscribe", sub: sub.id, view: sub.view, ...viewResume(sub) };
      case "events": {
        const since = sub.handlers.since();
        return since === null
          ? { type: "subscribe", sub: sub.id, view: { kind: "events" } }
          : { type: "subscribe", sub: sub.id, view: { kind: "events" }, resume: { since } };
      }
      case "agent":
        return {
          type: "subscribe",
          sub: sub.id,
          view: { kind: "agent", session_id: sub.sessionId },
        };
    }
  };

  /** Sends `sub` when a socket is open; otherwise the next open sends it. A list view the hidden tab
   *  let go waits for the tab to show, and one refused on this socket for the next socket. */
  const sendSubscribe = (sub: Subscription) => {
    if (socket === null || !isOpen) return;
    if (sub.kind === "list" && (sub.asleep || sub.refusedOn === socket)) return;
    socket.send(JSON.stringify(subscribeFrame(sub)));
    if (sub.kind !== "events") return;
    sub.cancelRetry?.();
    sub.cancelRetry = undefined;
    sub.started = false;
  };

  /** Sends `sub` again once the backoff of its refusals and ends in a row (`refusals`) is over. */
  const resendLater = (sub: EventsSubscription) => {
    sub.cancelRetry?.();
    sub.cancelRetry = after(resubscribeDelayMs(sub.refusals), () => {
      sub.cancelRetry = undefined;
      sendSubscribe(sub);
    });
    sub.refusals += 1;
  };

  /** The subscription `id` names when it is one of `kind`. A frame for one the page already
   *  dropped was in flight when it did. */
  const held = <K extends Subscription["kind"]>(
    id: string,
    kind: K
  ): Extract<Subscription, { kind: K }> | undefined => {
    const sub = subs.get(id);
    if (sub === undefined) return undefined;
    if (sub.kind !== kind) {
      console.error(`live socket: a ${kind} frame for a ${sub.kind} subscription`, id);
      return undefined;
    }
    return sub as Extract<Subscription, { kind: K }>;
  };

  const noteChange = (seq: string, changedAt: string | null) => {
    const position = BigInt(seq);
    if (changedSeq !== null && position < changedSeq) return;
    changedSeq = position;
    if (changedAt !== current.changedAt) update({ changedAt });
  };

  /** The body `sub` holds: its key's, or for a list subscription that took another over or resumed
   *  a slot's cursor, the body its resume's delta applies to until that delta lands. */
  const heldBody = (sub: ViewSubscription): DeliveryLiveBody | undefined =>
    queryClient.getQueryData<DeliveryLiveBody>(sub.queryKey) ??
    (sub.kind === "list" ? sub.resumeBody : undefined);

  /** Lands a snapshot or delta of `sub`: the body it leaves, a snapshot's or the held body with the
   *  delta applied (`heldBody`), is written under the subscription's key and answers its first
   *  load, and its seq and revisions move. False for a delta that came before any snapshot, which
   *  holds nothing to apply to. */
  const applyViewFrame = (
    sub: ViewSubscription,
    frame: DeliveryLiveSnapshot | DeliveryLiveDelta
  ): boolean => {
    let body: DeliveryLiveBody | undefined;
    if (frame.type === "snapshot") {
      sub.revs = frame.revs;
      body = frame.body;
    } else {
      if (sub.revs === null) {
        console.error("live socket: a delta arrived before its subscription's snapshot", frame);
        return false;
      }
      const held = heldBody(sub);
      body = held === undefined ? undefined : applyDelta(held, frame);
      sub.revs = applyRevs(sub.revs, frame.revs);
    }
    sub.seq = frame.seq;
    if (body !== undefined) {
      queryClient.setQueryData(sub.queryKey, body);
      sub.pending?.resolve(body);
      sub.pending = null;
    }
    return true;
  };

  /** A snapshot or delta, landed (`applyViewFrame`), then each kind's own steps. A delivery view's
   *  moves the change time, and a run it changed whose drill-down is open reads again. A list
   *  view's is handed to its kind's projection: Dispatch took the subscription, so a run of
   *  refusals of it is over, its rows are answered on this socket (`answeredIn`), and it moves no
   *  change time, since a list view reads no change log and its `seq` counts its own frames. A
   *  frame of a list subscription the hidden tab let go, and one of a subscription the page
   *  dropped, was in flight when it did. */
  const onViewFrame = (frame: DeliveryLiveSnapshot | DeliveryLiveDelta) => {
    const sub = subs.get(frame.sub);
    if (sub === undefined) return;
    switch (sub.kind) {
      case "delivery":
        if (!applyViewFrame(sub, frame)) return;
        noteChange(frame.seq, frame.changed_at);
        if (frame.type === "snapshot") return;
        // A run that changed may be one whose drill-down is open; only an open one reads again,
        // as a background read: the socket's delta asked for it, no one's press
        // (`readInBackground`).
        for (const run of frame.items.runs?.upsert ?? []) {
          void readInBackground(queryClient, () =>
            queryClient.invalidateQueries({ exact: true, queryKey: ["delivery", "run", run.id] })
          );
        }
        return;
      case "list":
        if (sub.asleep || !applyViewFrame(sub, frame)) return;
        sub.resumeBody = undefined;
        sub.refused = false;
        sub.refusedOn = null;
        sub.answeredIn = reopens;
        sub.handlers.onFrame(frame);
        reportListViews();
        noteResuming();
        return;
      default:
        console.error(
          "live socket: a frame for a subscription of another kind",
          frame.type,
          sub.kind,
          frame.sub
        );
    }
  };

  const onAgent = (frame: LiveAgentFrame, receivedAt: number, roundTrip: SocketRoundTrip) => {
    const sub = held(frame.sub, "agent");
    if (sub === undefined) return;
    switch (frame.event) {
      case "responder":
        return sub.handlers.onResponder(frame.data);
      case "replay":
        return sub.handlers.onReplay(frame.data);
      case "frame":
        return sub.handlers.onFrame(frame.data, receivedAt, roundTrip);
      default:
        console.error("live socket: an agent frame of an unknown event", frame satisfies never);
    }
  };

  const onEnded = (frame: LiveEnded) => {
    const sub = subs.get(frame.sub);
    if (sub === undefined) return;
    // Dispatch dropped this one subscription; the socket and every other subscription stay.
    if (sub.kind === "events") {
      sub.gap = true;
      // One that ended before it started - a database that does not answer ends each a second
      // after it is sent - waits out the backoff a refusal does rather than going again at once.
      if (!sub.started) return resendLater(sub);
    }
    // Any other goes again at once, a delivery or list view with its resume, which Dispatch
    // answers as it answers a reconnect's: a list view whose reader's access it could not judge
    // again is judged afresh. An agent view is told first (`AgentHandlers.onEnded`), and rebuilds
    // from the new subscription's replay.
    if (sub.kind === "agent") sub.handlers.onEnded(frame.reason);
    sendSubscribe(sub);
  };

  const failView = (sub: ViewSubscription, frame: LiveError) => {
    const failure = refusal(frame);
    if (sub.pending !== null) {
      sub.pending.reject(failure);
      sub.pending = null;
      return;
    }
    // A subscription that already answered fails as a failed refetch does, keeping its data. It
    // stays held here until Dispatch answers it again: a delivery view once Dispatch can (a
    // configuration saved, say), a list view once a later socket or the tab's resume sends it.
    const query = cache.find({ exact: true, queryKey: sub.queryKey });
    query?.setState({
      ...query.state,
      error: failure,
      errorUpdateCount: query.state.errorUpdateCount + 1,
      errorUpdatedAt: Date.now(),
      fetchFailureReason: failure,
      status: "error",
    });
  };

  /** Fails `sub` as Dispatch's refusal of it would (`BUILD_RETIRED`), once the page's build is
   *  retired: a delivery or list view's first load rejects and an answered one reads as a failed
   *  refetch, keeping its data (`failView`), and an agent view is let go and told it is
   *  unavailable. The event feed holds no load to fail; the shell offers Reload. */
  const failRetired = (sub: Subscription) => {
    if (sub.kind === "delivery" || sub.kind === "list") {
      failView(sub, BUILD_RETIRED);
    } else if (sub.kind === "agent") {
      remove(sub, false);
      sub.handlers.onUnavailable(BUILD_RETIRED.code, BUILD_RETIRED.message);
    }
  };

  const onError = (frame: LiveError) => {
    const sub = frame.sub === undefined ? undefined : subs.get(frame.sub);
    if (sub === undefined) {
      console.error("live socket: Dispatch refused a frame this page sent", frame);
      return;
    }
    // A refusal of a list view the hidden tab let go was in flight when it did.
    if (sub.kind === "list" && sub.asleep) return;
    switch (sub.kind) {
      case "delivery":
        failView(sub, frame);
        break;
      case "list":
        if (frame.code === "OAUTH_SCOPE_REQUIRED") {
          // The credential lacks the scope the kind needs, which no later socket changes: Dispatch
          // holds no subscription it refused, so the page lets the view go without telling it, and
          // refuses a later subscribe of it at once.
          scopeRefused.set(hashKey([sub.view]), frame);
          remove(sub, false);
          failView(sub, frame);
        } else {
          // A process of an older build does not serve the view (`INVALID_FRAME`), or Dispatch
          // serves it but could not answer it; either holds nothing of it, and the socket stays
          // open for every other subscription on it. No timer sends it again. An older build's
          // refusal keeps it off this socket (`refusedOn`), the tab's resume included, so the next
          // socket sends it; one of another code is sent again by a new socket or the tab's resume
          // once it shows after letting its views go. Its kind reads the route once for each run
          // of refusals in a row, whatever their codes, and the rows stay failed, not current,
          // until a frame serves the view again and ends the run (`onRefused`, told first so that
          // the body's failure is the refusal's and answers no hold of its own). A later refusal
          // in the run reads nothing. Each refusal answers the rows it holds on this socket
          // (`answeredIn`): its read fails, which marks them not current.
          if (frame.code === "INVALID_FRAME") sub.refusedOn = socket;
          if (!sub.refused) {
            sub.refused = true;
            sub.handlers.onRefused(refusal(frame));
            failView(sub, frame);
          }
          sub.answeredIn = reopens;
          noteResuming();
        }
        break;
      case "agent":
        // Dispatch holds no subscription it refused, so the page lets it go without telling it.
        remove(sub, false);
        sub.handlers.onUnavailable(frame.code, frame.message);
        break;
      case "events":
        // Dispatch holds no subscription it refused either, but the page never gives the feed up:
        // it is sent again after a backoff of its own, and its next start reports the gap.
        console.error("live socket: Dispatch refused the event feed", frame);
        sub.gap = true;
        resendLater(sub);
        break;
    }
    // While a release rolls out, the process this socket reached can be of an older build that
    // cannot serve a frame this page sends (a frame type or a view kind it does not know). Each
    // reconnect may reach another process, so the page closes the socket and reconnects through
    // the lost socket's backoff, and the reconnect subscribes again. A list view it refuses leaves
    // the socket open (above): every page holds one, so closing for it would close each socket such
    // a process takes, and the views it does serve would never answer.
    if (frame.code === "INVALID_FRAME" && sub.kind !== "list") refused();
  };

  /** Closes the socket a process refused a frame on and reconnects as a lost socket does, with
   *  its backoff. */
  const refused = () => {
    if (socket === null) return;
    letGo();
    retryLater();
  };

  const receive = (data: unknown, receivedAt: number, roundTrip: MeasuredSocketRoundTrip) => {
    lastFrameAt = Date.now();
    let parsed: unknown;
    try {
      parsed = JSON.parse(String(data));
    } catch (error) {
      console.error("live socket: a frame that is not JSON", data, error);
      return;
    }
    // Dispatch writes every frame from the contract's types (fixtures/live holds the server to
    // them), so an object naming its type is read as that type's frame; anything else is dropped.
    if (typeof parsed !== "object" || parsed === null || !("type" in parsed)) {
      console.error("live socket: a frame with no type", parsed);
      return;
    }
    const frame = parsed as LiveServerFrame;
    // A frame the process refused does not show that this process serves the page, so the backoff
    // keeps growing while each reconnect meets such a process.
    if (frame.type !== "error" || frame.code !== "INVALID_FRAME") attempt = 0;
    switch (frame.type) {
      case "heartbeat":
        roundTrip.record(frame.round_trip_ms);
        return;
      case "snapshot":
      case "delta":
        return onViewFrame(frame);
      case "freshness":
        return update({ verdict: { freshness: frame.freshness, stale: frame.stale } });
      case "events_start": {
        const sub = held(frame.sub, "events");
        if (sub === undefined) return;
        sub.refusals = 0;
        sub.started = true;
        const afterGap = sub.gap;
        sub.gap = false;
        if (afterGap)
          for (const listener of feedBacks.get(queryClient) ?? []) listener(frame.replay_complete);
        return sub.handlers.onStart(frame.since, afterGap, frame.replay_complete);
      }
      case "event":
        return held(frame.sub, "events")?.handlers.onEvent(frame.id, frame.event);
      case "agent":
        return onAgent(frame, receivedAt, roundTrip);
      case "ended":
        return onEnded(frame);
      case "error":
        return onError(frame);
      default:
        console.error("live socket: a frame of an unknown type", frame satisfies never);
    }
  };

  /** Every event feed subscription may have missed events by its next send. */
  const markGap = () => {
    for (const sub of subs.values()) if (sub.kind === "events") sub.gap = true;
  };

  /** A socket refused before it opened, or closed because its caller no longer resolves, can mean
   *  the person was signed out: reading `whoami` again puts a signed-out person on the sign-in
   *  page (`AuthGate`), at any point of an outage. */
  const checkSignIn = () => {
    const now = Date.now();
    if (now - signInCheckedAt < SIGN_IN_CHECK_MS) return;
    signInCheckedAt = now;
    void askSignInAgain(queryClient);
  };

  const reconnecting = () => {
    if (current.state === "reconnecting") return;
    update({ since: Date.now(), state: "reconnecting", resuming: false });
    cancelStuck = after(LIVE_SOCKET_STUCK_MS, () => update({ stuck: true }));
  };

  /** Lets go of the current socket, whose events the page ignores from now on, and stops checking
   *  it for silence. Returns it, for the caller that closes it. */
  const detach = (): WebSocket | null => {
    const detached = socket;
    socket = null;
    isOpen = false;
    roundTrip?.end();
    roundTrip = undefined;
    // A lost socket holds no started feed: the next socket's open handler tells its listeners and
    // `reachable` before it sends the feed again, and `eventsUp` reads the feed down until Dispatch
    // starts it there.
    for (const sub of subs.values()) if (sub.kind === "events") sub.started = false;
    stopSilenceCheck?.();
    stopSilenceCheck = undefined;
    return detached;
  };

  /** Lets the current socket go (4000): its subscriptions resume on the next, after a gap. */
  const letGo = () => {
    if (socket === null) return;
    detach()?.close(REPLACED);
    markGap();
    reconnecting();
  };

  const replaceIfSilent = () => {
    if (socket === null || Date.now() - lastFrameAt <= LIVE_SOCKET_SILENT_MS) return;
    letGo();
    open();
  };

  /** The tab has been hidden `LIST_HIDDEN_MS`: each list subscription is let go, keeping its seq,
   *  revs and body, and one made while the tab stays hidden starts let go. Delivery views, the
   *  event feed and agent views stay. A list let go waits for no resume's answer (`resuming`). */
  const sleepLists = () => {
    cancelListSleep = undefined;
    listsAsleep = true;
    for (const sub of subs.values()) {
      if (sub.kind !== "list" || sub.asleep) continue;
      sub.asleep = true;
      send({ type: "unsubscribe", sub: sub.id });
    }
    noteResuming();
  };

  /** The tab shows: a wait to let the list subscriptions go stops, and each one let go is
   *  subscribed again with its resume, under a sub of its own, so that a frame of the subscription
   *  it let go, still in flight, is not taken for the resume's answer. */
  const wakeLists = () => {
    cancelListSleep?.();
    cancelListSleep = undefined;
    if (!listsAsleep) return;
    listsAsleep = false;
    for (const sub of [...subs.values()]) {
      if (sub.kind !== "list" || !sub.asleep) continue;
      subs.delete(sub.id);
      sub.id = newId();
      sub.asleep = false;
      // The page let the view go itself, which is no lost socket, so its resume holds no pill
      // (`rowsUnconfirmed`); a socket that opens after a loss before Dispatch answers it holds the
      // pill for it as for any list.
      sub.answeredIn = reopens;
      subs.set(sub.id, sub);
      sendSubscribe(sub);
    }
  };

  const onVisibility = () => {
    if (document.visibilityState === "visible") {
      replaceIfSilent();
      wakeLists();
    } else {
      cancelListSleep ??= after(LIST_HIDDEN_MS, sleepLists);
    }
  };

  /** The network went: the socket is let go at once rather than left for the silence check, and
   *  the next one waits out the backoff, unless the network comes back first. */
  const onOffline = () => {
    unreachable();
    if (socket === null) return;
    letGo();
    retryLater();
  };

  /** The network came back: a backoff still waiting, or a handshake begun while it was gone, gives
   *  way to a socket opened now, and the backoff starts over. An open socket carrying frames
   *  stays. */
  const onOnline = () => {
    if (isOpen) return;
    attempt = 0;
    letGo();
    cancelReconnect?.();
    open();
  };

  const open = () => {
    cancelReconnect = undefined;
    const next = new WebSocket(liveSocketUrl());
    roundTrip?.end();
    const measured = createSocketRoundTrip();
    roundTrip = measured;
    socket = next;
    isOpen = false;
    // A handshake that never ends is as silent as an open socket that carries nothing.
    lastFrameAt = Date.now();
    stopSilenceCheck?.();
    const check = setInterval(replaceIfSilent, SILENCE_CHECK_MS);
    stopSilenceCheck = () => clearInterval(check);
    // Each listener ignores a socket the page has already let go, whose events still arrive.
    next.addEventListener("open", () => {
      if (socket !== next) return;
      isOpen = true;
      lastFrameAt = Date.now();
      cancelStuck?.();
      cancelStuck = undefined;
      // A handshake answers no read. After a loss, each list that holds rows from before it holds
      // the pill (`resuming`) until a frame or a refusal of it comes on this socket, or it is let
      // go; one that held no rows holds none, nor does one the tab wakes later (`wakeLists`). A
      // rotation (4001) is no loss, and a list still waiting since an earlier loss waits on.
      if (current.state === "reconnecting") reopens += 1;
      update({ since: null, state: "open", stuck: false, resuming: rowsUnconfirmed() });
      // Dispatch is reachable again, if the socket had been lost: a write waiting out its backoff
      // starts it over and is asked again now (`reachability.ts`).
      reachable("socket");
      for (const sub of subs.values()) sendSubscribe(sub);
    });
    next.addEventListener("message", (event) => {
      if (socket === next) receive(event.data, event.timeStamp, measured);
    });
    // WebKit can report a failed opening handshake only as an error, with no close event. Treat it
    // as the same dropped connection the close path handles, so the first page load retries rather
    // than remaining pending forever.
    next.addEventListener("error", () => {
      if (socket === next) lost(0);
    });
    next.addEventListener("close", (event) => {
      if (socket === next) lost(event.code);
    });
  };

  const lost = (code: number) => {
    const wasOpen = isOpen;
    detach();
    if (code === LIVE_SOCKET_BUILD_RETIRED_CLOSE) {
      // The page's build is retired: no reconnect, no listener to bring one back, every
      // subscription fails so its view draws its failed line, and the shell offers Reload, or
      // reloads a page nobody is looking at.
      retired = true;
      shutDown();
      for (const sub of [...subs.values()]) failRetired(sub);
      requireBuildReload();
      return;
    }
    if (wasOpen && code === LIVE_SOCKET_MAX_AGE_CLOSE) {
      // Dispatch rotated a socket that reached its age, or whose upgrade's assertion expired: every
      // subscription resumes on the next, nothing was missed, and nothing shows.
      open();
      return;
    }
    // The socket was lost, not rotated: Dispatch cannot be reached until the next one opens.
    unreachable();
    markGap();
    if (!wasOpen || code === CALLER_GONE) checkSignIn();
    reconnecting();
    // Dispatch's restart close starts the backoff over: another process is already serving, or
    // this one is coming back, so the page reconnects within the first attempt's spread. Every
    // page the restart closed gets that close at the same moment; spread, they reach the next
    // process over two seconds rather than in one burst.
    if (wasOpen && code === SERVICE_RESTART) attempt = 0;
    retryLater();
  };

  const retryLater = () => {
    cancelReconnect = after(reconnectDelayMs(attempt), open);
    attempt += 1;
  };

  const shutDown = () => {
    cancelReconnect?.();
    cancelReconnect = undefined;
    cancelStuck?.();
    cancelStuck = undefined;
    cancelListSleep?.();
    cancelListSleep = undefined;
    listsAsleep = false;
    document.removeEventListener("visibilitychange", onVisibility);
    window.removeEventListener("offline", onOffline);
    window.removeEventListener("online", onOnline);
    detach()?.close(1000);
    update({ since: null, state: "closed", stuck: false, resuming: false });
  };

  /**
   * Reports how many agent subscriptions this socket holds, on the `window` handle the live-view
   * registry writes its own snapshot to (`features/agent-view/live-views.ts`, D15). It is two
   * owners on one object: the registry writes `views` and this writes `agentSubscriptions`, and
   * neither touches the other's key. A browser check reads it to see what an open view costs and
   * that a sleeping one holds nothing - no subscription here is also no re-arming of the relay's
   * watch for that session, which then lapses. A number, written whenever an agent subscription
   * is added or dropped; it says nothing of what any session published.
   */
  const reportAgentSubscriptions = () => {
    let open = 0;
    for (const sub of subs.values()) if (sub.kind === "agent") open += 1;
    window.__dispatchLiveViews ??= {};
    window.__dispatchLiveViews.agentSubscriptions = open;
  };
  reportAgentSubscriptions();

  /**
   * Reports each list subscription on the same handle, as `listViews`, by its view's kind and
   * scope (`listViewName`): the `seq` of its last frame, the rows its body holds and the rows of
   * the read its kind projects that body into (`LiveListViewReport`). A browser check reads it to
   * see that a page's existing read holds the view's rows. Numbers alone, written on each frame,
   * whenever a list subscription is added or dropped, and whenever a read one is projected into
   * changes; it says nothing of what any row holds.
   */
  const reportListViews = () => {
    const views: Record<string, LiveListViewReport> = {};
    for (const sub of subs.values()) {
      if (sub.kind !== "list") continue;
      // Each list's revisions name the rows of the body they describe one to one - the body its
      // key holds, or the one its resume applies to - so that body's lists count them, at the
      // cost of a lookup rather than of a walk of every revision.
      let rows = 0;
      if (sub.revs !== null) {
        const body: unknown = heldBody(sub);
        const lists = body as Readonly<Record<string, readonly unknown[] | null>> | undefined;
        for (const list of Object.keys(sub.revs.items)) rows += lists?.[list]?.length ?? 0;
      }
      views[listViewName(sub.view)] = {
        seq: Number(sub.seq ?? 0),
        rows,
        projected: sub.handlers.projectedRows(),
      };
    }
    window.__dispatchLiveViews ??= {};
    window.__dispatchLiveViews.listViews = views;
  };

  /** A list subscription was added or dropped: the reads they are projected into are noted again,
   *  the list views reported, and `resuming` set again (`noteResuming`). */
  const listsChanged = () => {
    projectedReads.clear();
    for (const sub of subs.values())
      if (sub.kind === "list") projectedReads.add(sub.handlers.readHash);
    reportListViews();
    noteResuming();
  };

  const add = (sub: Subscription) => {
    subs.set(sub.id, sub);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (sub.kind === "list") listsChanged();
    if (retired) {
      // No socket opens for a retired page, so a subscription it makes after fails at once.
      failRetired(sub);
      return;
    }
    if (socket !== null) {
      sendSubscribe(sub);
    } else if (cancelReconnect === undefined) {
      document.addEventListener("visibilitychange", onVisibility);
      window.addEventListener("offline", onOffline);
      window.addEventListener("online", onOnline);
      // A tab hidden as its socket opens lets its list views go as one hidden after it opened.
      if (document.visibilityState === "hidden") {
        cancelListSleep ??= after(LIST_HIDDEN_MS, sleepLists);
      }
      update({ since: null, state: "connecting", stuck: false });
      open();
    }
  };

  /** Keeps the cursor `sub` holds as its slot's, for the slot's next subscription, where it is the
   *  slot's subscription still: its last frame's seq, its revisions and the body they describe,
   *  with the count of reopens at its last answer and the read that body is projected into. One
   *  with no snapshot yet leaves none. */
  const park = (sub: ListSubscription) => {
    if (sub.slot === undefined || slots.get(sub.slot) !== sub) return;
    const body = heldBody(sub);
    if (sub.seq === null || sub.revs === null || body === undefined) {
      parked.delete(sub.slot);
      return;
    }
    parked.set(sub.slot, {
      seq: sub.seq,
      revs: sub.revs,
      body,
      answeredIn: sub.answeredIn,
      readHash: sub.handlers.readHash,
    });
  };

  /** Drops `sub`, telling Dispatch when `unsubscribe`; a second call does nothing. */
  const remove = (sub: Subscription, unsubscribe: boolean) => {
    if (subs.get(sub.id) !== sub) return;
    subs.delete(sub.id);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (sub.kind === "list") {
      leaving.delete(sub);
      if (sub.slot !== undefined && slots.get(sub.slot) === sub) slots.delete(sub.slot);
      listsChanged();
    }
    if (sub.kind === "events") sub.cancelRetry?.();
    if ((sub.kind === "delivery" || sub.kind === "list") && byHash.get(sub.hash) === sub) {
      byHash.delete(sub.hash);
    }
    // Told even for a feed waiting out a backoff: Dispatch holds a subscription whose events
    // ended against the socket's cap of them until it is unsubscribed, and a page that never
    // said so would spend a slot of every such feed for the socket's life. An unsubscribe for a
    // sub Dispatch does not hold - one it refused - is no error there. A list view the hidden tab
    // let go was unsubscribed then.
    if (unsubscribe && !(sub.kind === "list" && sub.asleep)) {
      send({ type: "unsubscribe", sub: sub.id });
    }
    if (subs.size > 0 || idleClose) return;
    // A query switching keys drops its old subscription just before it adds its new one, so the
    // socket closes only if nothing subscribes again within this task.
    idleClose = true;
    queueMicrotask(() => {
      idleClose = false;
      if (subs.size === 0) shutDown();
    });
  };

  const newId = () => {
    nextId += 1;
    return `s${nextId}`;
  };

  const stopCache = cache.subscribe((event) => {
    if (event.type === "updated" && projectedReads.has(event.query.queryHash)) reportListViews();
    if (event.type === "observerAdded") {
      const sub = byHash.get(event.query.queryHash);
      if (sub?.kind === "list") leaving.delete(sub);
      return;
    }
    if (event.type === "removed" && cache.get(event.query.queryHash) === undefined) {
      // The read a kept cursor's rows are projected into left the cache - a sign-out's removal of
      // every query, a clear, its collection - so the rows it described are no longer the page's,
      // and no later subscription resumes from them, whoever reads next.
      for (const [slot, kept] of parked) {
        if (kept.readHash === event.query.queryHash) parked.delete(slot);
      }
    }
    if (event.type !== "observerRemoved" && event.type !== "removed") return;
    // gcTime 0 can collect the query a render built before its observer subscribes; subscribing
    // then builds a second query under the same hash, and the first still reports its own removal
    // afterwards (QueryCache.remove notifies for a query it no longer holds). The subscription
    // belongs to the query the cache holds now. That relies on every query under a live key being
    // built from queries.ts's live options, so the query the cache holds subscribes through
    // live.subscribe itself, which replaces the hash's subscription. A query built under one of
    // these keys any other way (a prefetch with its own queryFn, say) would break it: the live
    // query's final removal would be skipped and its subscription never dropped.
    const cached = cache.get(event.query.queryHash);
    if (cached !== undefined && cached !== event.query) return;
    if (event.type === "observerRemoved" && event.query.getObserversCount() > 0) return;
    const sub = byHash.get(event.query.queryHash);
    if (sub === undefined) return;
    if (event.type === "observerRemoved" && sub.kind === "list") {
      // Keep a list through a same-task observer hand-off. Its next observer can reuse the fresh
      // query without fetching; a changed chunk can instead take its slot over with a resume. One
      // let go with no successor leaves its slot its cursor (`park`), which the slot's next
      // subscription resumes from: a view of every session that names the page's sessions
      // meanwhile, or a route change whose readers mount after the last ones went.
      leaving.add(sub);
      queueMicrotask(() => {
        if (!leaving.delete(sub)) return;
        park(sub);
        remove(sub, true);
      });
    } else {
      remove(sub, true);
    }
    // A first load nothing observes any more can never settle now: revert it, so the query goes
    // idle and is collected rather than held fetching.
    if (event.type === "observerRemoved" && event.query.state.fetchStatus !== "idle") {
      void event.query.cancel({ revert: true });
    }
  });

  return {
    subscribe(queryKey, view) {
      const hash = hashKey(queryKey);
      const previous = byHash.get(hash);
      if (previous !== undefined) remove(previous, true);
      const pending = Promise.withResolvers<DeliveryLiveBody>();
      const sub: DeliverySubscription = {
        kind: "delivery",
        hash,
        id: newId(),
        pending,
        queryKey,
        revs: null,
        seq: null,
        view,
      };
      byHash.set(hash, sub);
      add(sub);
      return pending.promise;
    },
    subscribeList(queryKey, view, handlers, slot) {
      const scope = scopeRefused.get(hashKey([view]));
      if (scope !== undefined) return Promise.reject(refusal(scope));
      const hash = hashKey(queryKey);
      const previous = byHash.get(hash);
      if (previous !== undefined) remove(previous, true);
      // The slot's subscription of the set before leaves its cursor in the slot, as the one let go
      // there last did; one with no body yet leaves none, and is only let go. This one resumes
      // from the slot's cursor.
      const from = slot === undefined ? undefined : slots.get(slot);
      if (from !== undefined) park(from);
      const kept = slot === undefined ? undefined : parked.get(slot);
      if (slot !== undefined) parked.delete(slot);
      const pending = Promise.withResolvers<DeliveryLiveBody>();
      const sub: ListSubscription = {
        kind: "list",
        hash,
        id: newId(),
        handlers,
        pending,
        queryKey,
        refused: false,
        refusedOn: null,
        resumeBody: kept?.body,
        // Rows of the cursor from before a loss that no answer has come for since hold the pill
        // until this one's resume is answered (`rowsUnconfirmed`).
        answeredIn: kept?.answeredIn ?? reopens,
        revs: kept?.revs ?? null,
        seq: kept?.seq ?? null,
        slot,
        view,
        // One the tab subscribes once it has let its list views go waits for the tab to show.
        asleep: listsAsleep,
      };
      byHash.set(hash, sub);
      if (slot !== undefined) slots.set(slot, sub);
      add(sub);
      // The old set's subscription goes after the new one is sent, and each of its later frames
      // is dropped with it.
      if (from !== undefined) remove(from, true);
      return pending.promise as Promise<LiveListBody>;
    },
    subscribeEvents(handlers) {
      const sub: EventsSubscription = {
        kind: "events",
        id: newId(),
        handlers,
        gap: false,
        started: false,
        refusals: 0,
        cancelRetry: undefined,
      };
      add(sub);
      return () => remove(sub, true);
    },
    subscribeAgent(sessionId, handlers) {
      const sub: AgentSubscription = { kind: "agent", id: newId(), sessionId, handlers };
      add(sub);
      return () => remove(sub, true);
    },
    state: () => current,
    eventsUp() {
      if (!isOpen) return false;
      for (const sub of subs.values()) {
        // A refusal leaves `started` as it stood and schedules the next send (`resendLater`).
        if (sub.kind === "events" && sub.started && sub.cancelRetry === undefined) return true;
      }
      return false;
    },
    onState(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    close() {
      stopCache();
      for (const sub of subs.values()) if (sub.kind === "events") sub.cancelRetry?.();
      const heldLists = projectedReads.size > 0;
      subs.clear();
      reportAgentSubscriptions();
      if (heldLists) listsChanged();
      byHash.clear();
      slots.clear();
      parked.clear();
      leaving.clear();
      shutDown();
    },
  };
}

const sockets = new WeakMap<QueryClient, LiveSocket>();

/** The one live socket of `queryClient`, created on first use. */
export function liveSocketFor(queryClient: QueryClient): LiveSocket {
  let live = sockets.get(queryClient);
  if (live === undefined) {
    live = createLiveSocket(queryClient);
    sockets.set(queryClient, live);
  }
  return live;
}

/** Whether `queryClient`'s live feed is up: its socket open and the event feed's subscription on
 *  it started by Dispatch (`events_start`) since the page last sent it, with no send of it waiting
 *  (`LiveSocket.eventsUp`). False if the client has no socket. Asking opens no socket. */
export function liveFeedUp(queryClient: QueryClient): boolean {
  return sockets.get(queryClient)?.eventsUp() === true;
}

/** Each client's listeners for its live feed coming back (`onLiveFeedBack`). */
const feedBacks = new WeakMap<QueryClient, Set<(replayComplete: boolean) => void>>();

/** Calls `listener` each time an events subscription of `queryClient`'s socket starts again after
 *  a gap - Dispatch's `events_start` after the socket was lost, or after Dispatch ended or refused
 *  the subscription - with whether Dispatch replayed the whole gap (`replay_complete`); not at a
 *  start that follows no gap, the subscription's first or the one after a 4001
 *  (`EventsHandlers.onStart`). Answers the listener's removal. It opens no socket, as `liveFeedUp`
 *  opens none: a reader that listens while the client has no socket hears the feed come back once
 *  a socket made for it carries one. */
export function onLiveFeedBack(
  queryClient: QueryClient,
  listener: (replayComplete: boolean) => void
): () => void {
  let listeners = feedBacks.get(queryClient);
  if (listeners === undefined) {
    listeners = new Set();
    feedBacks.set(queryClient, listeners);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** The live socket's whole state, for the freshness row, which shows the last change time. */
export function useLiveSocketState(): LiveSocketState {
  const live = liveSocketFor(useQueryClient());
  return useSyncExternalStore(live.onState, live.state);
}

/** What the shell's connection pill shows. */
export type LiveSocketPill = "none" | "reconnecting" | "stuck";

/** What the connection pill reads of the browser's budget of background starts
 *  (`background-admission.ts`): whether its storage refused, and word when it does. */
type BudgetStorage = Pick<BackgroundAdmission, "onStorageRefused" | "storageRefused">;

/**
 * The connection pill's one value of the socket's state, and of the browser's budget of
 * background starts: `admission`, the page's own (`backgroundAdmission`) unless a test gives one.
 * `stuck` once reconnecting has gone on for `LIVE_SOCKET_STUCK_MS`; `reconnecting` while the
 * socket is lost, and after the next one opens until each list view that holds rows from before
 * the loss has, on a socket opened since, its first frame or a refusal, or is let go
 * (`resuming`), since a handshake answers no read and until then those rows are not known to be
 * current; `none` otherwise. The shell reads it rather than the whole state, so a change time that
 * moves with every delivery delta re-renders nothing there.
 *
 * Storage that refuses the budget holds every background read of the page for the rest of its
 * life - the refreshes events ask for among them - so the page no longer updates on its own,
 * whatever its socket does: the pill reads `stuck` from then on, live updates not reaching the
 * page, and its Reload loads a page that opens the storage anew. A person's reads and writes never
 * wait for the budget, and go on meanwhile.
 */
export function useLiveSocketPill(admission: BudgetStorage = backgroundAdmission): LiveSocketPill {
  const live = liveSocketFor(useQueryClient());
  const budgetRefused = useSyncExternalStore(
    useCallback((changed: () => void) => admission.onStorageRefused(changed), [admission]),
    () => admission.storageRefused
  );
  const socket = useSyncExternalStore(live.onState, () => {
    const { resuming, stuck, state } = live.state();
    if (stuck) return "stuck";
    return state === "reconnecting" || resuming ? "reconnecting" : "none";
  });
  return budgetRefused ? "stuck" : socket;
}
