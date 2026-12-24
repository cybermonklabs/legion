import type { AgentStreamResponder } from "@legion/contracts";
import type { QueryKey } from "@tanstack/react-query";

import type { SocketRoundTrip } from "../lib/timing-contract";
import type {
  DeliveryLiveBody,
  DeliveryLiveRevs,
  DeliveryLiveView,
  DeliveryTimelineWithMeasures,
  LiveEnded,
} from "./types";

export type LiveSocketConnection = "connecting" | "open" | "reconnecting" | "closed";

/** The freshness row's verdict as Dispatch last sent it in a `freshness` frame, which it sends to
 *  every subscriber when the verdict changes and to a subscription right after its first answer:
 *  the freshness object and the sources past their threshold. */
export interface DeliveryLiveVerdict {
  readonly freshness: DeliveryTimelineWithMeasures["freshness"];
  readonly stale: readonly string[];
}

export interface LiveSocketState {
  readonly state: LiveSocketConnection;
  readonly since: number | null;
  readonly stuck: boolean;
  readonly changedAt: string | null;
  readonly verdict: DeliveryLiveVerdict | null;
}

/** The event feed's side of its subscription. */
export interface EventsHandlers {
  since(): string | null;
  onStart(since: string, afterGap: boolean, replayComplete: boolean): void;
  onEvent(id: string, event: unknown): void;
}

/** An agent live view's side of its subscription. */
export interface AgentHandlers {
  onResponder(data: AgentStreamResponder): void;
  onReplay(data: unknown): void;
  onFrame(data: unknown, receivedAt: number, roundTrip: SocketRoundTrip): void;
  onEnded(reason: LiveEnded["reason"]): void;
  onUnavailable(code: string, message: string): void;
}

/** An issue's `backlink_count` view's side of its subscription. */
export interface BacklinkCountHandlers {
  onFrame(count: number | null | undefined): void;
  onRefused(code: string, message: string): void;
}

export interface LiveSocket {
  subscribe(queryKey: QueryKey, view: DeliveryLiveView): Promise<DeliveryLiveBody>;
  subscribeEvents(handlers: EventsHandlers): () => void;
  subscribeAgent(sessionId: string, handlers: AgentHandlers): () => void;
  subscribeBacklinkCount(issue: string, handlers: BacklinkCountHandlers): () => void;
  state(): LiveSocketState;
  eventsUp(): boolean;
  onState(listener: (state: LiveSocketState) => void): () => void;
  close(): void;
}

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
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  pending: PendingLoad | null;
}

export interface EventsSubscription {
  readonly kind: "events";
  readonly id: string;
  readonly handlers: EventsHandlers;
  gap: boolean;
  started: boolean;
  refusals: number;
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
  heldBySocket: boolean;
}

export type Subscription =
  | DeliverySubscription
  | EventsSubscription
  | AgentSubscription
  | BacklinkCountSubscription;

/** What the shell's connection pill shows. */
export type LiveSocketPill = "none" | "reconnecting" | "stuck";
