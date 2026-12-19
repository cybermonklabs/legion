// Public and internal state, handler, and subscription types for the page's one live socket
// (`api/live-socket.ts`).

import type { AgentStreamResponder } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";

import type { DeliveryFreshness } from "../features/delivery/lib/freshness";
import type { SocketRoundTrip } from "../lib/timing-contract";
import type { DeliveryLiveBody, DeliveryLiveRevs, DeliveryLiveView, LiveEnded } from "./types";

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
  onFrame(data: unknown, receivedAt: number, roundTrip: SocketRoundTrip): void;
  /** Dispatch ended this subscription (`LiveEnded`): the relay fell behind or dropped the view.
   *  Told before the page sends the subscription again, which it does at once; the view's
   *  connection to the session has ended, and it rebuilds from the new subscription's replay. */
  onEnded(reason: LiveEnded["reason"]): void;
  /** An error frame for this subscription. Terminal: the page drops the subscription and never
   *  sends it again. */
  onUnavailable(code: string, message: string): void;
}

/** An issue's `backlink_count` view's side of its subscription. */
export interface BacklinkCountHandlers {
  /** A `backlink_count` frame, with its `count` as Dispatch sent it. The subscription's first
   *  frame, on its first send and again on each reconnect's, carries the reader's stored count of
   *  the issue, a number, or `null` where none is stored: the page reads the issue again only where
   *  that differs from the number it shows, or is `null`. Every later frame (a notice: the issue's
   *  stored count moved), and every frame of a build that predates the count, carries none
   *  (`undefined`): the page reads the issue again for the number. */
  onFrame(count: number | null | undefined): void;
  /** An error frame that ends this subscription: the issue is one the caller may not read, or
   *  Dispatch refuses the view for another reason. Terminal: the page drops the subscription,
   *  unsubscribes it so Dispatch lets go of the slot it holds, never sends it again, and keeps the
   *  socket and the event feed, whose refresh reads the issue. Not called for `INVALID_FRAME`,
   *  which a process of an older build answers during a roll: the page keeps the subscription for
   *  the next socket and sends it again there. */
  onRefused(code: string, message: string): void;
}

export interface LiveSocket {
  /** Subscribes `queryKey`'s query to the delivery `view`, replacing any subscription it held.
   *  Resolves with the snapshot's body, which is also written to the cache; every later change is
   *  written there. */
  subscribe(queryKey: QueryKey, view: DeliveryLiveView): Promise<DeliveryLiveBody>;
  /** Subscribes the event feed; returns the unsubscribe. */
  subscribeEvents(handlers: EventsHandlers): () => void;
  /** Subscribes session `sessionId`'s agent stream; returns the unsubscribe. */
  subscribeAgent(sessionId: string, handlers: AgentHandlers): () => void;
  /** Subscribes issue `issue`'s backlink count notice; returns the unsubscribe. */
  subscribeBacklinkCount(issue: string, handlers: BacklinkCountHandlers): () => void;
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

export interface DeliverySubscription {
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

export interface EventsSubscription {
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

export interface AgentSubscription {
  readonly kind: "agent";
  readonly id: string;
  readonly sessionId: string;
  readonly handlers: AgentHandlers;
}

export interface BacklinkCountSubscription {
  readonly kind: "backlink_count";
  readonly id: string;
  readonly issue: string;
  readonly handlers: BacklinkCountHandlers;
  /** Whether the open socket's process holds this subscription: set as the page sends it, cleared
   *  when that socket is let go and when its process refuses the view as unknown
   *  (`INVALID_FRAME`). Leaving a view the socket does not hold sends no unsubscribe. */
  heldBySocket: boolean;
}

export type Subscription =
  | DeliverySubscription
  | EventsSubscription
  | AgentSubscription
  | BacklinkCountSubscription;

/** What the shell's connection pill shows. */
export type LiveSocketPill = "none" | "reconnecting" | "stuck";
