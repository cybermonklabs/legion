import type { AgentStreamResponder } from "./agent-stream";
import type { LegionIssueResponse } from "./dispatch-api.generated";
import type { DispatchEvent } from "./dispatch-api-events";
import type { LegionBoardResponse } from "./dispatch-api-v2.generated";

export type DeliveryLiveView =
  | { readonly kind: "legion"; readonly project: string }
  | { readonly kind: "legion_issue"; readonly issue: string };

export interface DeliveryLiveRevs {
  readonly items: Readonly<Record<string, never>>;
  readonly maps: Readonly<Record<string, never>>;
  readonly counts: Readonly<Record<string, never>>;
  readonly fields: Readonly<Record<string, string>>;
}
export interface DeliveryLiveRevChanges {
  readonly fields?: Readonly<Record<string, string>>;
}

export interface DeliveryLiveResume {
  readonly seq: string;
  readonly revs: DeliveryLiveRevs;
}

export interface EventsLiveView {
  readonly kind: "events";
}
export interface AgentLiveView {
  readonly kind: "agent";
  readonly session_id: string;
}
export type LiveView = DeliveryLiveView | EventsLiveView | AgentLiveView;

export interface EventsLiveResume {
  readonly since: string;
}

interface LiveSubscribeTo<V extends LiveView, R> {
  readonly type: "subscribe";
  readonly sub: string;
  readonly view: V;
  readonly resume?: R;
}
export type LiveSubscribe =
  | LiveSubscribeTo<DeliveryLiveView, DeliveryLiveResume>
  | LiveSubscribeTo<EventsLiveView, EventsLiveResume>
  | LiveSubscribeTo<AgentLiveView, never>;
export interface LiveUnsubscribe {
  readonly type: "unsubscribe";
  readonly sub: string;
}
export type LiveClientFrame = LiveSubscribe | LiveUnsubscribe;

export type DeliveryLiveBody = LegionBoardResponse | LegionIssueResponse;

export interface DeliveryLiveSnapshot {
  readonly type: "snapshot";
  readonly sub: string;
  readonly seq: string;
  readonly changed_at: string | null;
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}
export interface DeliveryLiveDelta {
  readonly type: "delta";
  readonly sub: string;
  readonly seq: string;
  readonly changed_at: string | null;
  readonly set: Readonly<Record<string, unknown>>;
  readonly items: Readonly<Record<string, never>>;
  readonly maps: Readonly<Record<string, never>>;
  readonly counts: Readonly<Record<string, never>>;
  readonly revs: DeliveryLiveRevChanges;
}
export interface LiveEventsStart {
  readonly type: "events_start";
  readonly sub: string;
  readonly since: string;
  readonly replay_complete: boolean;
}
export interface LiveEventFrame {
  readonly type: "event";
  readonly sub: string;
  readonly id: string;
  readonly event: DispatchEvent;
}
interface LiveAgentEvent<E extends string, D> {
  readonly type: "agent";
  readonly sub: string;
  readonly event: E;
  readonly data: D;
}
export type LiveAgentFrame =
  | LiveAgentEvent<"responder", AgentStreamResponder>
  | LiveAgentEvent<"replay", unknown>
  | LiveAgentEvent<"frame", unknown>;
export interface LiveEnded {
  readonly type: "ended";
  readonly sub: string;
  readonly reason: "behind" | "dropped";
}
export interface LiveError {
  readonly type: "error";
  readonly sub?: string;
  readonly code: string;
  readonly message: string;
}
export interface LiveHeartbeat {
  readonly type: "heartbeat";
  readonly round_trip_ms?: number;
}
export type LiveServerFrame =
  | DeliveryLiveSnapshot
  | DeliveryLiveDelta
  | LiveEventsStart
  | LiveEventFrame
  | LiveAgentFrame
  | LiveEnded
  | LiveError
  | LiveHeartbeat;
