import type { AgentStreamResponder } from "./agent-stream";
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
}
/** One issue's count of what references it, as Dispatch keeps it in the background. Dispatch
 *  registers the subscription first and then sends its first `backlink_count` frame, which carries
 *  the reader's stored count of the issue (`count`), as
 *  `GET /api/v1/issues/{key}?referenced_by_count=stored` answers it for that reader, or `null`
 *  where none is stored; then one frame each time a count of the issue is stored, which carries no
 *  count, so the page reads the issue again for the number. It names its issue and nothing else,
 *  and takes no resume. Dispatch refuses an issue that does not exist and one the socket's caller
 *  may not read alike, `NOT_FOUND`; a build that predates the view refuses it `INVALID_FRAME`. */
export interface BacklinkCountLiveView {
  readonly kind: "backlink_count";
  /** The issue's key. */
  readonly issue: string;
}
export type LiveView = DeliveryLiveView | EventsLiveView | AgentLiveView | BacklinkCountLiveView;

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
  | LiveSubscribeTo<AgentLiveView, never>
  | LiveSubscribeTo<BacklinkCountLiveView, never>;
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
export interface LiveBacklinkCount {
  readonly type: "backlink_count";
  readonly sub: string;
  readonly issue: string;
  readonly count?: number | null;
}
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
  | LiveBacklinkCount
  | LiveEnded
  | LiveError
  | LiveHeartbeat;
