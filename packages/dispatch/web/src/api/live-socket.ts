// The page's one live socket: one websocket to `GET /ws/live` per query client, over which every
// live subscription of the page runs. The live-owned queries (`meta.live`: `api/queries.ts`'s
// legion-read view and the Evals tab's evals, evals-layout, items and project-timeline views, and
// `api/legion-issue.ts`'s legion_issue view) subscribe to their views (LEGION-690): Dispatch
// answers each with a snapshot, the matching GET route's body, and
// from then on sends only what changed, and this client writes both into the query cache with
// `setQueryData`, so the page renders them as any read. A view that grows (the Evals tab's
// timeline, by its limit) sends its subscription again with the view that holds more and a resume,
// and Dispatch answers what it lacks. The event feed (`subscribeEvents`) and each agent live view
// (`subscribeAgent`) ride the same socket with handlers of their own. Nothing here reads on a
// timer: a lost socket reconnects and resumes every subscription, a delivery view from the last
// change it applied with the revisions it holds and the event feed from the last event it applied,
// and Dispatch answers what changed since. Dispatch rotates every socket once it reaches its age,
// or, behind Identity-Aware Proxy, once the assertion its upgrade carried expires (close 4001); the
// page reopens at once, with a fresh assertion, and shows nothing of it. The socket's address names
// the page's build, since a browser sets no header on a websocket, and Dispatch closes the socket of
// a retired build with 4002: the page stops reconnecting and asks the shell for a reload. A page of
// the Evals tab opens its socket from its head, before its code has loaded, and subscribes the
// tab's first views there (`live-boot.ts`); the page's socket takes that socket over as the page
// starts (`adoptLiveBoot`), and gives each view's query the head's subscription of it. A page of the
// Evals tab keeps the frames of its two largest views unparsed until its first screen has painted
// (`holdLiveFrames`), and reads them, in the order they arrived, once it has.

import type { AgentStreamResponder } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import {
  LIVE_SOCKET_BUILD_RETIRED_CLOSE,
  LIVE_SOCKET_WEB_BUILD_PARAM,
} from "@legion/contracts/dispatch-api-limits";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { applyDelta, applyRevs } from "../features/delivery/lib/applyDelta";
import type { DeliveryFreshness } from "../features/delivery/lib/freshness";
import { runningBuild } from "./build";
import { ApiError } from "./client";
import { requireBuildReload } from "./event-compatibility";
import { type LiveBoot, liveSocketUrl, takeLiveBoot } from "./live-boot";
import { askSignInAgain } from "./query-client";
import { reachable, unreachable } from "./reachability";
import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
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
 *  process refused a frame of a subscription the page holds. */
const REPLACED = 4000;

/** The status the matching GET route answers each error frame's code with, so the page's error
 *  handling (`isDeliveryNotConfigured`, the shared retry policy) reads a live refusal as it read
 *  the route's. Any other code is the server's own failure. */
const ERROR_STATUS: Readonly<Partial<Record<string, number>>> = {
  BUILD_RETIRED: 410,
  DELIVERY_NOT_CONFIGURED: 404,
  EVAL_NOT_FOUND: 404,
  INVALID_FRAME: 400,
  INVALID_PROJECT: 400,
  INVALID_QUERY: 400,
  LEGION_NOT_CONFIGURED: 404,
  NOT_FOUND: 404,
  PROJECT_NOT_FOUND: 404,
};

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

/** An agent live view's side of its subscription. */
export interface AgentHandlers {
  onResponder(data: AgentStreamResponder): void;
  /** The session's replay, as the session published it: Dispatch relays it unread
   *  (`LiveAgentFrame`), so the handler checks it before it renders it. */
  onReplay(data: unknown): void;
  /** One frame the session published, unread by Dispatch as a replay is. */
  onFrame(data: unknown): void;
  /** An error frame for this subscription. Terminal: the page drops the subscription and never
   *  sends it again. */
  onUnavailable(code: string, message: string): void;
}

export interface LiveSocket {
  /** Subscribes `queryKey`'s query to the delivery `view`, replacing any subscription it held.
   *  Resolves with the snapshot's body, which is also written to the cache; every later change is
   *  written there. */
  subscribe(queryKey: QueryKey, view: DeliveryLiveView): Promise<DeliveryLiveBody>;
  /** Grows `queryKey`'s subscription to `view`, a view that holds more of the same rows (a
   *  project-timeline view's higher `limit`): the same `sub` is sent again with a resume of the
   *  change it last applied and the revisions it holds, so Dispatch answers only what it lacks,
   *  and every later resume names `view`. Returns false, and sends nothing, for a key with no
   *  subscription or one whose snapshot has not landed. */
  grow(queryKey: QueryKey, view: DeliveryLiveView): boolean;
  /** Subscribes the event feed; returns the unsubscribe. */
  subscribeEvents(handlers: EventsHandlers): () => void;
  /** Subscribes session `sessionId`'s agent stream; returns the unsubscribe. */
  subscribeAgent(sessionId: string, handlers: AgentHandlers): () => void;
  /** Unsubscribes every view the page's head subscribed (`adoptLiveBoot`) that no query has taken
   *  over (`subscribe`): the route whose views they were has subscribed its own. */
  releaseUnclaimed(): void;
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
  /** The view it shows, which `grow` replaces with one that holds more. */
  view: DeliveryLiveView;
  /** The last change applied, and what the page holds, once a snapshot arrived. */
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  /** The first load's promise, until the snapshot or an error frame settles it. */
  pending: PendingLoad | null;
}

/** A view the page's head subscribed (`live-boot.ts`) that no query has taken over yet: what
 *  Dispatch has sent of it, for the query of the same view, which takes it over (`subscribe`). */
interface UnclaimedSubscription {
  readonly kind: "unclaimed";
  readonly id: string;
  /** Its view's hash (`viewKey`), by which a query of the same view finds it. */
  readonly key: string;
  readonly view: DeliveryLiveView;
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  /** Its body as its snapshot and every delta since left it; undefined before its snapshot. */
  body: DeliveryLiveBody | undefined;
  /** Dispatch's refusal of it before any snapshot, which the query that takes it over fails with,
   *  as it would have failed its own subscribe. */
  refusal: ApiError | undefined;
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

type Subscription =
  | DeliverySubscription
  | UnclaimedSubscription
  | EventsSubscription
  | AgentSubscription;

/** The key a view is found by, whatever order its members were written in. */
const viewKey = (view: DeliveryLiveView): string => hashKey([view]);

/** The key of one deploy run's drill-down read (`projectDeployRunQuery`, `api/queries.ts`), which
 *  a project-timeline delta of the run's row reads again. Here, as `queries.ts` imports this
 *  module and the reverse would be a cycle. */
export function projectDeployRunKey(project: string, repo: string, id: number) {
  return ["project-deploy-run", project, repo, id] as const;
}

/** The address of a socket the page opens: the live route, naming the page's build where it has
 *  one (`runningBuild`), since a browser sets no header on a websocket. */
function pageSocketUrl(): string {
  const build = runningBuild();
  return liveSocketUrl(
    build === "" ? "" : `?${new URLSearchParams({ [LIVE_SOCKET_WEB_BUILD_PARAM]: build })}`
  );
}

/** What keeps the frames of some of a client's delivery subscriptions unread (`holdLiveFrames`):
 *  its snapshots and deltas, and the errors and ends that follow them, are held as they came off
 *  the socket, unparsed, and read in the order they arrived once nothing keeps them. */
export interface FrameHold {
  /** Whether the frames of a subscription to `view` are kept. */
  readonly keeps: (view: DeliveryLiveView) => boolean;
  /** Whether Dispatch refusing a subscription to `view` ends the hold. */
  readonly endsOnRefusal: (view: DeliveryLiveView) => boolean;
}

/** A frame kept for subscription `sub`, as it came off the socket. */
interface KeptFrame {
  readonly sub: string;
  readonly data: unknown;
}

/** What one client's sockets keep frames for (`holdLiveFrames`): the holds standing, and each
 *  socket's reading of the frames it kept, which a hold calls as it ends. */
interface ClientHolds {
  readonly holds: Set<FrameHold>;
  readonly readers: Set<() => void>;
}

const clientHolds = new WeakMap<QueryClient, ClientHolds>();

/** `queryClient`'s holds, made on first use. */
function holdsOf(queryClient: QueryClient): ClientHolds {
  let held = clientHolds.get(queryClient);
  if (held === undefined) {
    held = { holds: new Set(), readers: new Set() };
    clientHolds.set(queryClient, held);
  }
  return held;
}

/** The start of every frame Dispatch writes of one subscription: its type, then its `sub`
 *  (`DeliveryLiveSnapshot`, `DeliveryLiveDelta`, `LiveEnded` and `LiveError` in
 *  api/live_frames.go, whose fields are written in that order). */
const FRAME_PREFIX = /^\{"type":"([a-z_]+)","sub":"([^"\\]*)"/;

/** The type and the subscription `data`, a frame off the socket, names: read from its first
 *  bytes, with no parse of the frame. A frame that does not start so (another order of fields,
 *  which Dispatch does not write) is parsed for them when it names a sub at all. Undefined for a
 *  frame that names none, and for one that is not JSON, which the frame's own reading reports. */
function subOfFrame(data: unknown): { readonly type: string; readonly sub: string } | undefined {
  const text = String(data);
  const prefix = FRAME_PREFIX.exec(text);
  if (prefix !== null) return { sub: prefix[2] ?? "", type: prefix[1] ?? "" };
  if (!text.includes('"sub"')) return undefined;
  try {
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed !== "object" || parsed === null) return undefined;
    const { sub, type } = parsed as { sub?: unknown; type?: unknown };
    return typeof sub === "string" && typeof type === "string" ? { sub, type } : undefined;
  } catch {
    return undefined;
  }
}

/** Whether the page can do without a view of this kind: a process that does not serve it (an
 *  older build, while a release rolls out) refuses it alone. The page falls back to what it
 *  does without it, so the refusal fails that subscription and nothing else: the socket stays,
 *  and no other view of the tab is refused with it. */
const optionalView = (view: DeliveryLiveView): boolean => view.kind === "evals-layout";

/** The performance mark a delivery subscription's snapshot sets once its frame is parsed
 *  (`onSnapshot`), which a browser measurement of the page reads (packages/envoy's
 *  evalbench/tab/paint.ts observes every `dispatch:` mark); nothing else does. Each snapshot
 *  replaces its subscription's mark, and the subscription's removal clears it, so the timeline
 *  holds at most one for each subscription open. */
function snapshotMark(sub: string): string {
  return `dispatch:live-snapshot:${sub}`;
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

export function createLiveSocket(
  queryClient: QueryClient,
  boot: LiveBoot | null = null
): LiveSocket {
  const cache = queryClient.getQueryCache();
  const { holds, readers } = holdsOf(queryClient);
  const subs = new Map<string, Subscription>();
  const byHash = new Map<string, DeliverySubscription>();
  /** The views the head subscribed that no query has taken over, by `viewKey`. */
  const unclaimed = new Map<string, UnclaimedSubscription>();
  const listeners = new Set<(state: LiveSocketState) => void>();
  let current: LiveSocketState = {
    state: "closed",
    since: null,
    stuck: false,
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
  /** The frames kept for a subscription a hold keeps (`FrameHold`), in the order they arrived. */
  let kept: KeptFrame[] = [];

  const update = (next: Partial<LiveSocketState>) => {
    current = { ...current, ...next };
    for (const listener of listeners) listener(current);
  };

  const send = (frame: LiveClientFrame) => {
    if (socket !== null && isOpen) socket.send(JSON.stringify(frame));
  };

  const subscribeFrame = (sub: Subscription): LiveSubscribe => {
    switch (sub.kind) {
      case "delivery":
      case "unclaimed":
        return sub.seq !== null && sub.revs !== null
          ? {
              type: "subscribe",
              sub: sub.id,
              view: sub.view,
              resume: { seq: sub.seq, revs: sub.revs },
            }
          : { type: "subscribe", sub: sub.id, view: sub.view };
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

  /** Sends `sub` when a socket is open; otherwise the next open sends it. */
  const sendSubscribe = (sub: Subscription) => {
    if (socket === null || !isOpen) return;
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

  /** The delivery subscription `id` names: a query's, or one the head sent that no query has taken
   *  over. A frame for one the page already dropped was in flight when it did. */
  const viewHeld = (id: string): DeliverySubscription | UnclaimedSubscription | undefined => {
    const sub = subs.get(id);
    if (sub === undefined || sub.kind === "delivery" || sub.kind === "unclaimed") return sub;
    console.error(`live socket: a delivery frame for a ${sub.kind} subscription`, id);
    return undefined;
  };

  const noteChange = (seq: string, changedAt: string | null) => {
    const position = BigInt(seq);
    if (changedSeq !== null && position < changedSeq) return;
    changedSeq = position;
    if (changedAt !== current.changedAt) update({ changedAt });
  };

  const onSnapshot = (frame: DeliveryLiveSnapshot) => {
    const sub = viewHeld(frame.sub);
    if (sub === undefined) return;
    // The frame's parse has ended (`receive`): its mark says when.
    performance.clearMarks(snapshotMark(sub.id));
    performance.mark(snapshotMark(sub.id));
    sub.seq = frame.seq;
    sub.revs = frame.revs;
    if (sub.kind === "unclaimed") {
      sub.body = frame.body;
      sub.refusal = undefined;
    } else {
      queryClient.setQueryData(sub.queryKey, frame.body);
      sub.pending?.resolve(frame.body);
      sub.pending = null;
    }
    noteChange(frame.seq, frame.changed_at);
  };

  const onDelta = (frame: DeliveryLiveDelta) => {
    const sub = viewHeld(frame.sub);
    if (sub === undefined) return;
    if (sub.revs === null) {
      console.error("live socket: a delta arrived before its subscription's snapshot", frame);
      return;
    }
    if (sub.kind === "unclaimed") {
      if (sub.body !== undefined) sub.body = applyDelta(sub.body, frame);
    } else {
      queryClient.setQueryData<DeliveryLiveBody>(
        sub.queryKey,
        (data: DeliveryLiveBody | undefined) =>
          data === undefined ? data : applyDelta(data, frame)
      );
    }
    sub.seq = frame.seq;
    sub.revs = applyRevs(sub.revs, frame.revs);
    noteChange(frame.seq, frame.changed_at);
    // A project-timeline run row that changed may be one whose drill-down is open
    // (`projectDeployRunQuery`'s key, by the row's repository); only an open one reads again. A
    // key no query holds is asked of the cache alone, not of an invalidation's walks of it.
    const { view } = sub;
    if (view.kind !== "project-timeline") return;
    for (const row of frame.items.items?.upsert ?? []) {
      if ("kind" in row && (row.kind === "deploy" || row.kind === "failed_run")) {
        const queryKey = projectDeployRunKey(view.project, row.repo, row.id);
        if (cache.get(hashKey(queryKey)) !== undefined) {
          void queryClient.invalidateQueries({ exact: true, queryKey });
        }
      }
    }
  };

  const onAgent = (frame: LiveAgentFrame) => {
    const sub = held(frame.sub, "agent");
    if (sub === undefined) return;
    switch (frame.event) {
      case "responder":
        return sub.handlers.onResponder(frame.data);
      case "replay":
        return sub.handlers.onReplay(frame.data);
      case "frame":
        return sub.handlers.onFrame(frame.data);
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
    sendSubscribe(sub);
  };

  /** The error a GET route answers with where Dispatch refused a delivery view with `frame`. */
  const refusalOf = (frame: LiveError) =>
    new ApiError(ERROR_STATUS[frame.code] ?? 500, { code: frame.code, error: frame.message });

  const failDelivery = (sub: DeliverySubscription, frame: LiveError) => {
    const failure = refusalOf(frame);
    if (sub.pending !== null) {
      sub.pending.reject(failure);
      sub.pending = null;
      return;
    }
    // A subscription that already answered fails as a failed refetch does, keeping its data. It
    // stays subscribed: Dispatch answers it again once it can (a configuration saved, say).
    const query = cache.find({ exact: true, queryKey: sub.queryKey });
    if (query === undefined) return;
    const fail = () =>
      query.setState({
        ...query.state,
        error: failure,
        errorUpdateCount: query.state.errorUpdateCount + 1,
        errorUpdatedAt: Date.now(),
        fetchFailureReason: failure,
        status: "error",
      });
    if (query.state.fetchStatus !== "fetching") return fail();
    // Its snapshot was applied in this very turn, as the frames a hold kept are, and its first
    // load has not landed in the query: the landing would clear the failure, which is therefore
    // written once the load has left the query.
    const stop = cache.subscribe((event) => {
      if (event.query !== query) return;
      if (event.type !== "removed" && query.state.fetchStatus === "fetching") return;
      stop();
      if (event.type !== "removed") fail();
    });
  };

  /** Fails `sub` as Dispatch's refusal of it would (`BUILD_RETIRED`), once the page's build is
   *  retired: a delivery view's first load rejects and an answered one reads as a failed refetch,
   *  keeping its data (`failDelivery`), and an agent view is let go and told it is unavailable. The
   *  event feed holds no load to fail; the shell offers Reload. */
  const failRetired = (sub: Subscription) => {
    if (sub.kind === "delivery") {
      failDelivery(sub, BUILD_RETIRED);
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
    const view = sub.kind === "delivery" || sub.kind === "unclaimed" ? sub.view : undefined;
    const optional = view !== undefined && optionalView(view);
    switch (sub.kind) {
      case "delivery":
        failDelivery(sub, frame);
        // Dispatch holds no subscription it refused: one the page can do without is let go, so
        // no later socket sends it again to a process that refuses it again.
        if (optional) remove(sub, false);
        break;
      case "unclaimed":
        // Refused before its snapshot, it fails the query that takes it over, as that query's own
        // subscribe would have failed. Refused after it, it is let go: the query of its view
        // subscribes it on its own, and is answered as Dispatch answers then.
        if (sub.body === undefined) sub.refusal = refusalOf(frame);
        else remove(sub, true);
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
    // A view whose frames a hold keeps, that Dispatch refuses, has nothing to wait for.
    if (view !== undefined) releaseHolds((hold) => hold.endsOnRefusal(view));
    // While a release rolls out, the process this socket reached can be of an older build that
    // cannot serve a frame this page sends (a frame type or a view kind it does not know). Each
    // reconnect may reach another process, so the page closes the socket and reconnects through
    // the lost socket's backoff, and the reconnect subscribes again. Not for a view the page can
    // do without (`optionalView`): the process serves the rest, and the socket stays.
    if (frame.code === "INVALID_FRAME" && !optional) refused();
  };

  /** Closes the socket a process refused a frame on and reconnects as a lost socket does, with
   *  its backoff. */
  const refused = () => {
    if (socket === null) return;
    letGo();
    retryLater();
  };

  /** Reads `data`, a frame as it came off the socket, and handles it. */
  const handle = (data: unknown) => {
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
        return;
      case "snapshot":
        return onSnapshot(frame);
      case "delta":
        return onDelta(frame);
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
        return onAgent(frame);
      case "ended":
        return onEnded(frame);
      case "error":
        return onError(frame);
      default:
        console.error("live socket: a frame of an unknown type", frame satisfies never);
    }
  };

  /** Whether any hold keeps the frames of a subscription to `view`. */
  const heldView = (view: DeliveryLiveView): boolean => {
    for (const hold of holds) if (hold.keeps(view)) return true;
    return false;
  };

  /** Keeps `data`, a frame off the socket, where a hold keeps it, unread: a snapshot or a delta
   *  of a subscription a hold keeps, and an error or an end of one whose frames are kept already,
   *  so that everything of it is read in the order it arrived. Any other frame is read at once, an
   *  error among them: a refusal of a view stands for the view, whatever it held. */
  const keepWhileHeld = (data: unknown): boolean => {
    if (holds.size === 0) return false;
    const named = subOfFrame(data);
    if (named === undefined) return false;
    const sub = subs.get(named.sub);
    if (sub === undefined || (sub.kind !== "delivery" && sub.kind !== "unclaimed")) return false;
    const keeps =
      named.type === "snapshot" || named.type === "delta"
        ? heldView(sub.view)
        : (named.type === "error" || named.type === "ended") &&
          kept.some((frame) => frame.sub === named.sub);
    if (keeps) kept.push({ data, sub: named.sub });
    return keeps;
  };

  const receive = (data: unknown) => {
    lastFrameAt = Date.now();
    if (!keepWhileHeld(data)) handle(data);
  };

  const applyKept = () => {
    // The frames of a subscription no hold keeps now are read in the order they arrived, those of
    // one the page dropped meanwhile not at all; the rest stay kept.
    const ready: KeptFrame[] = [];
    kept = kept.filter((frame) => {
      const sub = subs.get(frame.sub);
      if (sub === undefined) return false;
      if ((sub.kind === "delivery" || sub.kind === "unclaimed") && heldView(sub.view)) return true;
      ready.push(frame);
      return false;
    });
    for (const frame of ready) handle(frame.data);
  };
  readers.add(applyKept);

  /** Ends each hold of this client that `ends` names, and reads what it kept. */
  const releaseHolds = (ends: (hold: FrameHold) => boolean) => {
    let released = false;
    for (const hold of [...holds]) {
      if (ends(hold)) {
        holds.delete(hold);
        released = true;
      }
    }
    if (released) applyKept();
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
    update({ since: Date.now(), state: "reconnecting" });
    cancelStuck = after(LIVE_SOCKET_STUCK_MS, () => update({ stuck: true }));
  };

  /** Lets go of the current socket, whose events the page ignores from now on, and stops checking
   *  it for silence. Returns it, for the caller that closes it. */
  const detach = (): WebSocket | null => {
    const detached = socket;
    socket = null;
    isOpen = false;
    // A lost socket holds no started feed: the next socket's open handler tells its listeners and
    // `reachable` before it sends the feed again, and `eventsUp` reads the feed down until Dispatch
    // starts it there.
    for (const sub of subs.values()) if (sub.kind === "events") sub.started = false;
    // A view the head subscribed that no query has taken over goes with the socket it was sent on:
    // a query of it subscribes it on the next.
    dropUnclaimed(false);
    // What it kept is lost with it: a snapshot kept for a hold is not applied, so the next socket
    // subscribes it again with no resume.
    kept = [];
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

  const onVisibility = () => {
    if (document.visibilityState === "visible") replaceIfSilent();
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

  /** Makes `next` the page's socket, read until the page lets it go and checked for silence until
   *  then; once it opens, every subscription is sent on it. */
  const attach = (next: WebSocket) => {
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
      opened();
      for (const sub of subs.values()) sendSubscribe(sub);
    });
    next.addEventListener("message", (event) => {
      if (socket === next) receive(event.data);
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

  /** The page's socket has opened. */
  const opened = () => {
    isOpen = true;
    lastFrameAt = Date.now();
    cancelStuck?.();
    cancelStuck = undefined;
    update({ since: null, state: "open", stuck: false });
    // Dispatch is reachable again, if the socket had been lost: a write waiting out its backoff
    // starts it over and is asked again now (`reachability.ts`).
    reachable("socket");
  };

  const open = () => {
    cancelReconnect = undefined;
    attach(new WebSocket(pageSocketUrl()));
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
    document.removeEventListener("visibilitychange", onVisibility);
    window.removeEventListener("offline", onOffline);
    window.removeEventListener("online", onOnline);
    detach()?.close(1000);
    update({ since: null, state: "closed", stuck: false });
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

  /** Starts the first socket since nothing was subscribed: says it is connecting, and listens for
   *  the page's visibility and its network until the page lets the socket go (`shutDown`). */
  const startConnecting = () => {
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("offline", onOffline);
    window.addEventListener("online", onOnline);
    update({ since: null, state: "connecting", stuck: false });
  };

  const add = (sub: Subscription) => {
    subs.set(sub.id, sub);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (retired) {
      // No socket opens for a retired page, so a subscription it makes after fails at once.
      failRetired(sub);
      return;
    }
    if (socket !== null) {
      sendSubscribe(sub);
    } else if (cancelReconnect === undefined) {
      startConnecting();
      open();
    }
  };

  /** Drops `sub`, telling Dispatch when `unsubscribe`; a second call does nothing. */
  const remove = (sub: Subscription, unsubscribe: boolean) => {
    if (subs.get(sub.id) !== sub) return;
    subs.delete(sub.id);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (sub.kind === "events") sub.cancelRetry?.();
    if (sub.kind === "delivery" && byHash.get(sub.hash) === sub) byHash.delete(sub.hash);
    if (sub.kind === "unclaimed" && unclaimed.get(sub.key) === sub) unclaimed.delete(sub.key);
    if (sub.kind === "delivery" || sub.kind === "unclaimed") {
      performance.clearMarks(snapshotMark(sub.id));
      kept = kept.filter((frame) => frame.sub !== sub.id);
    }
    // Told even for a feed waiting out a backoff: Dispatch holds a subscription whose events
    // ended against the socket's cap of them until it is unsubscribed, and a page that never
    // said so would spend a slot of every such feed for the socket's life. An unsubscribe for a
    // sub Dispatch does not hold - one it refused - is no error there.
    if (unsubscribe) send({ type: "unsubscribe", sub: sub.id });
    if (subs.size > 0 || idleClose) return;
    // A query switching keys drops its old subscription just before it adds its new one, so the
    // socket closes only if nothing subscribes again within this task.
    idleClose = true;
    queueMicrotask(() => {
      idleClose = false;
      if (subs.size === 0) shutDown();
    });
  };

  /** Drops every view the head subscribed that no query has taken over, telling Dispatch when
   *  `unsubscribe`. */
  const dropUnclaimed = (unsubscribe: boolean) => {
    for (const sub of [...subs.values()]) if (sub.kind === "unclaimed") remove(sub, unsubscribe);
  };

  const newId = () => {
    nextId += 1;
    return `s${nextId}`;
  };

  const stopCache = cache.subscribe((event) => {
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
    remove(sub, true);
    // A first load nothing observes any more can never settle now: revert it, so the query goes
    // idle and is collected rather than held fetching.
    if (event.type === "observerRemoved" && event.query.state.fetchStatus !== "idle") {
      void event.query.cancel({ revert: true });
    }
  });

  /** Takes the head's socket over (`live-boot.ts`): each view it subscribed, held for the query of
   *  that view (`subscribe`), the socket, and every frame that has arrived on it, read now, in
   *  order. The head sent its subscribes as the socket opened; where it saw no open, the socket's
   *  open sends them here, with every other subscription. */
  const adopt = (head: LiveBoot) => {
    for (const { sub, view } of head.subs) {
      const fromHead: UnclaimedSubscription = {
        body: undefined,
        id: sub,
        key: viewKey(view),
        kind: "unclaimed",
        refusal: undefined,
        revs: null,
        seq: null,
        view,
      };
      subs.set(fromHead.id, fromHead);
      unclaimed.set(fromHead.key, fromHead);
    }
    startConnecting();
    attach(head.socket);
    if (head.sent) opened();
    for (const data of head.frames) receive(data);
  };
  if (boot !== null) adopt(boot);

  return {
    subscribe(queryKey, view) {
      const hash = hashKey(queryKey);
      const previous = byHash.get(hash);
      if (previous !== undefined) remove(previous, true);
      const pending = Promise.withResolvers<DeliveryLiveBody>();
      const head = unclaimed.get(viewKey(view));
      const sub: DeliverySubscription = {
        kind: "delivery",
        hash,
        id: head?.id ?? newId(),
        pending,
        queryKey,
        revs: head?.revs ?? null,
        seq: head?.seq ?? null,
        view,
      };
      byHash.set(hash, sub);
      // The first load settles with what the cache holds by then rather than with the snapshot's
      // body: frames applied in the turn the snapshot was, as the frames a hold kept are, have
      // moved the cache on, and the load's own write of the snapshot would put it back.
      const firstLoad = () =>
        pending.promise.then(
          (snapshot) => queryClient.getQueryData<DeliveryLiveBody>(queryKey) ?? snapshot
        );
      if (head === undefined) {
        add(sub);
        return firstLoad();
      }
      // The head's subscription of this view becomes this query's: Dispatch holds it already, so
      // nothing is sent, and what Dispatch has sent of it settles the first load.
      unclaimed.delete(head.key);
      subs.set(sub.id, sub);
      if (head.body !== undefined) {
        sub.pending = null;
        return Promise.resolve(head.body);
      }
      if (head.refusal !== undefined) {
        sub.pending = null;
        // Dispatch holds no subscription it refused: one the page can do without is let go.
        if (optionalView(view)) remove(sub, false);
        return Promise.reject(head.refusal);
      }
      return firstLoad();
    },
    grow(queryKey, view) {
      const sub = byHash.get(hashKey(queryKey));
      if (sub === undefined || sub.seq === null || sub.revs === null) return false;
      sub.view = view;
      sendSubscribe(sub);
      return true;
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
    releaseUnclaimed() {
      dropUnclaimed(true);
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
      subs.clear();
      reportAgentSubscriptions();
      byHash.clear();
      unclaimed.clear();
      kept = [];
      readers.delete(applyKept);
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

/** Makes the live socket the page's head opened (`live-boot.ts`), where it opened one that is
 *  still up, `queryClient`'s, with every view the head subscribed and every frame that has
 *  arrived on it: the page calls it once as it starts, before anything subscribes (`main.tsx`). */
export function adoptLiveBoot(queryClient: QueryClient): void {
  const boot = takeLiveBoot();
  if (boot === null) return;
  if (sockets.has(queryClient)) {
    // The client has a socket of its own already: the head's has nothing to give it.
    boot.socket.close(1000);
    return;
  }
  sockets.set(queryClient, createLiveSocket(queryClient, boot));
}

/** Unsubscribes every view the page's head subscribed that no query of `queryClient` has taken
 *  over (`LiveSocket.releaseUnclaimed`). Asking opens no socket. */
export function releaseLiveBoot(queryClient: QueryClient): void {
  sockets.get(queryClient)?.releaseUnclaimed();
}

/** Keeps the frames of the delivery subscriptions of `queryClient`'s live socket that `hold`
 *  names unread, as they come off the socket, until the returned release, or until Dispatch
 *  refuses a view `hold` ends on (`FrameHold.endsOnRefusal`): each is then read in the order it
 *  arrived, as a frame off the socket is. The page calls it before it adopts its head's socket
 *  (`adoptLiveBoot`), whose frames are read as that socket is taken over. A subscription whose
 *  frames are kept answers nothing, and a query of it stays loading, until the release. */
export function holdLiveFrames(queryClient: QueryClient, hold: FrameHold): () => void {
  const { holds, readers } = holdsOf(queryClient);
  holds.add(hold);
  return () => {
    if (!holds.delete(hold)) return;
    for (const read of [...readers]) read();
  };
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

/** The connection pill's one value of the socket's state. The shell reads it rather than the
 *  whole state, so a change time that moves with every delivery delta re-renders nothing there. */
export function useLiveSocketPill(): LiveSocketPill {
  const live = liveSocketFor(useQueryClient());
  return useSyncExternalStore(live.onState, () => {
    const { stuck, state } = live.state();
    if (stuck) return "stuck";
    return state === "reconnecting" ? "reconnecting" : "none";
  });
}
