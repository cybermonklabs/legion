export interface ActivityUnknown {
  readonly detail: string;
  readonly reason: string;
}

export interface ActivityWindow {
  readonly from: string;
  readonly to: string;
}

export interface TimelineMark {
  readonly at: string;
  readonly author: string | null;
  readonly author_kind: "person" | "agent" | null;
  readonly bucket: number;
  readonly href: string | null;
  readonly id: string;
  readonly kind: string;
  readonly label: string;
  readonly truncated: boolean;
}

export interface IssueRef {
  readonly key: string;
  readonly title: string;
}

export interface SessionEnd {
  readonly at: string;
  readonly how: "released" | "closed";
}

export interface SessionStep {
  readonly at: string;
  readonly error_type: string;
  readonly is_error: boolean;
  readonly kind: "tool" | "model";
  readonly name: string;
}

export interface ToolTime {
  readonly calls: number;
  readonly ms: number;
}

export interface SpanTime {
  readonly active_ms: number;
  readonly by_tool: Readonly<Record<string, ToolTime>>;
  readonly model_ms: number;
  readonly span_ms: number;
  readonly tool_ms: number;
  readonly waiting_ms: number;
  readonly work_ms: number;
}

export interface SpanBucket {
  readonly active_ms: number;
  readonly at: string;
  readonly bucket: number;
  readonly compactions: number;
  readonly model_ms: number;
  readonly tool_ms: number;
  readonly waiting_ms: number;
  readonly work_ms: number;
}

export interface SessionCompaction {
  readonly at: string;
  readonly id: string;
}

export interface SessionToolCall {
  readonly call_id: string;
  readonly duration_ms: number;
  readonly ended_at: string;
  readonly error_type: string;
  readonly is_error: boolean;
  readonly started_at: string;
  readonly tool: string;
  readonly wait_kind: string;
}

export interface SessionCost {
  readonly calls: number;
  readonly unpriced_calls: number;
  readonly usd_recorded: number;
}

interface SessionFigures {
  readonly activity: readonly SpanBucket[];
  readonly alive: boolean | null;
  readonly alive_unknown: ActivityUnknown | null;
  readonly claimed_at: string | null;
  readonly compactions: readonly SessionCompaction[];
  readonly cost: SessionCost | null;
  readonly cost_unknown: ActivityUnknown | null;
  readonly ended: SessionEnd | null;
  readonly errors: number | null;
  readonly last_event_at: string | null;
  readonly last_step: SessionStep | null;
  readonly role: string | null;
  readonly session_id: string;
  readonly started_at: string | null;
  readonly time_by_part: SpanTime | null;
  readonly title: string | null;
}

export interface SessionSubagent {
  readonly activity: readonly SpanBucket[];
  readonly agent_name: string;
  readonly compactions: readonly SessionCompaction[];
  readonly errors: number | null;
  readonly last_event_at: string | null;
  readonly last_step: SessionStep | null;
  readonly parent_session_id: string;
  readonly session_id: string;
  readonly started_at: string | null;
  readonly time_by_part: SpanTime | null;
}

export interface SessionDetail extends SessionFigures {
  readonly agent_name: string | null;
  readonly bucket_ms: number;
  readonly buckets: number;
  readonly events: readonly TimelineMark[];
  readonly issues: readonly IssueRef[];
  readonly longest_tool_calls: readonly SessionToolCall[];
  readonly observed_at: string;
  readonly parent_session_id: string | null;
  readonly spans_unknown: ActivityUnknown | null;
  readonly subagents: readonly SessionSubagent[];
  readonly window: ActivityWindow;
}

export interface SubagentBucket {
  readonly active: number;
  readonly at: string;
  readonly bucket: number;
  readonly compactions: number;
}

export interface SubagentSum {
  readonly activity: readonly SubagentBucket[];
  readonly by_name: Readonly<Record<string, number>>;
  readonly compactions: number;
  readonly count: number;
  readonly last_step_at: string | null;
  readonly time_by_part: SpanTime;
}

export interface IssueAgent extends SessionFigures {
  readonly longest_tool_calls: readonly SessionToolCall[];
  readonly subagents: SubagentSum | null;
}

export interface IssueSessions {
  readonly bucket_ms: number;
  readonly buckets: number;
  readonly issue: IssueRef;
  readonly items: readonly IssueAgent[];
  readonly observed_at: string;
  readonly spans_unknown: ActivityUnknown | null;
  readonly subagents_parent_unknown: SubagentSum | null;
  readonly window: ActivityWindow;
}

export interface ActivityReadQuery {
  readonly cut?: string;
  readonly from: string;
  readonly project: string;
  readonly to: string;
}

export interface IssueSessionsQuery extends ActivityReadQuery {
  readonly role?: string;
}

export const ISSUE_SESSIONS_ROUTE = "/api/v2/issues/{key}/activity/sessions";

export const SESSION_ACTIVITY_ROUTE = "/api/v2/sessions/{id}/activity";

declare module "@legion/contracts/dispatch-api-v2" {
  interface paths {
    "/api/v2/issues/{key}/activity/sessions": {
      get: {
        parameters: { path: { key: string }; query?: IssueSessionsQuery };
        responses: { 200: { content: { "application/json": IssueSessions } } };
      };
    };
    "/api/v2/sessions/{id}/activity": {
      get: {
        parameters: { path: { id: string }; query?: ActivityReadQuery };
        responses: { 200: { content: { "application/json": SessionDetail } } };
      };
    };
  }
}
