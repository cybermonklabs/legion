import type { AgentStreamResponder } from "./agent-stream";
import type { AgentStreamStateFrameName } from "./agent-stream-tools";
import type {
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
  LegionBoardResponse,
  LegionIssueResponse,
} from "./dispatch-api.generated";
import type { DispatchEvent } from "./dispatch-api-events";

export type DeliveryLiveWindow =
  | { readonly preset: 7 | 14 | 28 | 84 }
  | { readonly from: string; readonly to: string };

export type DeliveryLiveView =
  | { readonly kind: "timeline"; readonly window: DeliveryLiveWindow; readonly query: string }
  | { readonly kind: "measures"; readonly window: DeliveryLiveWindow; readonly query: string }
  | { readonly kind: "pipeline"; readonly at?: string }
  | { readonly kind: "legion"; readonly project: string }
  | { readonly kind: "legion_issue"; readonly issue: string };

export type DeliveryLiveList = "prs" | "runs" | "session_groups";
interface DeliveryLiveMapFields {
  readonly issue_titles: DeliveryTimelineWithMeasures["issue_titles"];
  readonly session_titles: DeliveryTimelineWithMeasures["session_titles"];
  readonly session_pr_counts: DeliveryTimelineWithMeasures["session_pr_counts"];
  readonly components: DeliveryTimelineWithMeasures["components"];
}
export type DeliveryLiveMap = keyof DeliveryLiveMapFields;
export type DeliveryLiveCounts = "facet_counts" | "color_counts";

export interface DeliveryLiveRevs {
  readonly items: Readonly<Partial<Record<DeliveryLiveList, Readonly<Record<string, string>>>>>;
  readonly maps: Readonly<Partial<Record<DeliveryLiveMap, Readonly<Record<string, string>>>>>;
  readonly counts: Readonly<
    Partial<Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, string>>>>>>
  >;
  readonly fields: Readonly<Record<string, string>>;
}
export interface DeliveryLiveRevChanges {
  readonly items?: Readonly<
    Partial<Record<DeliveryLiveList, Readonly<Record<string, string | null>>>>
  >;
  readonly maps?: Readonly<
    Partial<Record<DeliveryLiveMap, Readonly<Record<string, string | null>>>>
  >;
  readonly counts?: Readonly<
    Partial<
      Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, string | null>>>>>
    >
  >;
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
  /** The state frames the page reads, which Dispatch names in each replay request for this view
   *  (`AgentStreamControlMessage.frames`); a page that names none gets none in a replay. An older
   *  Dispatch ignores the member. */
  readonly frames?: readonly AgentStreamStateFrameName[];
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

export type DeliveryLiveBody =
  | DeliveryTimelineWithMeasures
  | DeliveryMeasuresResponse
  | DeliveryPipelineResponse
  | LegionBoardResponse
  | LegionIssueResponse;

export interface DeliveryLiveSnapshot {
  readonly type: "snapshot";
  readonly sub: string;
  readonly seq: string;
  readonly changed_at: string | null;
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}
export interface DeliveryLiveItemChanges<L extends DeliveryLiveList> {
  readonly upsert: NonNullable<DeliveryTimelineWithMeasures[L]>;
  readonly remove: readonly string[];
}
export interface DeliveryLiveDelta {
  readonly type: "delta";
  readonly sub: string;
  readonly seq: string;
  readonly changed_at: string | null;
  readonly set: Readonly<Record<string, unknown>>;
  readonly items: { readonly [L in DeliveryLiveList]?: DeliveryLiveItemChanges<L> };
  readonly maps: {
    readonly [M in DeliveryLiveMap]?: Readonly<
      Record<string, NonNullable<DeliveryLiveMapFields[M]>[string] | null>
    >;
  };
  readonly counts: Readonly<
    Partial<
      Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, number | null>>>>>
    >
  >;
  readonly revs: DeliveryLiveRevChanges;
}
export interface DeliveryLiveFreshness {
  readonly type: "freshness";
  readonly freshness: DeliveryTimelineWithMeasures["freshness"];
  readonly stale: readonly string[];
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
  | DeliveryLiveFreshness
  | LiveEventsStart
  | LiveEventFrame
  | LiveAgentFrame
  | LiveEnded
  | LiveError
  | LiveHeartbeat;
