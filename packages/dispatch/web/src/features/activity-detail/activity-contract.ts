export interface ActivityUnknown {
  readonly detail: string;
  readonly reason: string;
}

export interface ActivityWindow {
  readonly from: string;
  readonly to: string;
}

export interface ActivityTelemetry {
  readonly note: string | null;
  readonly state: "configured" | "not_configured" | "failed";
}

export interface ActivityCoverage {
  readonly detail: string | null;
  readonly source: string;
  readonly state: "complete" | "partial" | "unknown";
  readonly through: string | null;
}

export interface TimelineBucket {
  readonly bucket: number;
  readonly compactions: number;
  readonly sessions: number;
  readonly subagents: number;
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

export type TimeByState = Readonly<Record<string, number>>;

export interface SessionNow {
  readonly since: string;
  readonly state: string;
  readonly tool: string | null;
}

export interface SkillLoad {
  readonly method: string;
  readonly name: string;
  readonly partial: boolean;
}

export interface SessionToolCall {
  readonly call_id: string;
  readonly class: string;
  readonly duration_ms: number | null;
  readonly ended_at: string | null;
  readonly exit_code: number | null;
  readonly host_ref: string;
  readonly is_async: boolean | null;
  readonly is_error: boolean | null;
  readonly session_id: string;
  readonly skill_loads: readonly SkillLoad[];
  readonly started_at: string | null;
  readonly tool: string | null;
}

export interface SessionAgent {
  readonly activity: readonly TimelineBucket[];
  readonly activity_unknown: ActivityUnknown | null;
  readonly compactions: number | null;
  readonly compactions_unknown: ActivityUnknown | null;
  readonly ended_at: string | null;
  readonly host_ref: string;
  readonly last_event_at: string | null;
  readonly now: SessionNow | null;
  readonly now_unknown: ActivityUnknown | null;
  readonly role: string | null;
  readonly session_id: string;
  readonly started_at: string | null;
  readonly title: string | null;
}

export interface SessionEvent {
  readonly at: string;
  readonly id: string;
}

export interface SessionSkillRead {
  readonly at: string;
  readonly host_ref: string;
  readonly method: string;
  readonly name: string;
  readonly partial: boolean;
  readonly session_id: string;
}

export interface CutCoverage {
  readonly detail: string;
  readonly state: "approximate" | "held" | "unknown";
}

export interface SessionDetail {
  readonly active_ms: number | null;
  readonly active_ms_unknown: ActivityUnknown | null;
  readonly activity: readonly TimelineBucket[];
  readonly activity_unknown: ActivityUnknown | null;
  readonly bucket_ms: number;
  readonly buckets: number;
  readonly compactions: readonly SessionEvent[] | null;
  readonly compactions_unknown: ActivityUnknown | null;
  readonly coverage: readonly ActivityCoverage[];
  readonly cut_coverage: CutCoverage | null;
  readonly ended_at: string | null;
  readonly events: readonly TimelineMark[];
  readonly events_unknown: ActivityUnknown | null;
  readonly host_ref: string;
  readonly issues: readonly string[];
  readonly last_event_at: string | null;
  readonly last_event_at_unknown: ActivityUnknown | null;
  readonly longest_tool_calls: readonly SessionToolCall[];
  readonly longest_tool_calls_unknown: ActivityUnknown | null;
  readonly now: SessionNow | null;
  readonly now_unknown: ActivityUnknown | null;
  readonly observed_at: string;
  readonly parent_session: string | null;
  readonly reach: "link" | "visit";
  readonly role: string | null;
  readonly session_id: string;
  readonly skills: readonly SessionSkillRead[] | null;
  readonly skills_unknown: ActivityUnknown | null;
  readonly started_at: string | null;
  readonly subagents: readonly SessionAgent[];
  readonly subagents_unknown: ActivityUnknown | null;
  readonly telemetry: ActivityTelemetry;
  readonly time_by_state: TimeByState | null;
  readonly time_by_state_unknown: ActivityUnknown | null;
  readonly title: string | null;
  readonly window: ActivityWindow;
  readonly worker_role: string;
}

export interface RoleSession {
  readonly active_ms: number | null;
  readonly active_ms_unknown: ActivityUnknown | null;
  readonly activity: readonly TimelineBucket[];
  readonly activity_unknown: ActivityUnknown | null;
  readonly cut_coverage: CutCoverage | null;
  readonly ended_at: string;
  readonly host_ref: string;
  readonly last_event_at: string | null;
  readonly last_event_at_unknown: ActivityUnknown | null;
  readonly now: SessionNow | null;
  readonly now_unknown: ActivityUnknown | null;
  readonly role: string;
  readonly session_id: string;
  readonly started_at: string;
  readonly time_by_state: TimeByState | null;
  readonly time_by_state_unknown: ActivityUnknown | null;
  readonly title: string | null;
}

export interface IssueSessions {
  readonly bucket_ms: number;
  readonly buckets: number;
  readonly coverage: readonly ActivityCoverage[];
  readonly items: readonly RoleSession[];
  readonly limit: number;
  readonly observed_at: string;
  readonly offset: number;
  readonly telemetry: ActivityTelemetry;
  readonly total: number | null;
  readonly total_unknown: ActivityUnknown | null;
  readonly window: ActivityWindow;
}

export interface ActivityReadQuery {
  readonly cut?: string;
  readonly from: string;
  readonly project: string;
  readonly to: string;
}

export interface IssueSessionsQuery extends ActivityReadQuery {
  readonly limit?: number;
  readonly offset?: number;
  readonly role?: string;
}

export interface SessionActivityQuery extends ActivityReadQuery {
  readonly include?: string;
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
        parameters: { path: { id: string }; query?: SessionActivityQuery };
        responses: { 200: { content: { "application/json": SessionDetail } } };
      };
    };
  }
}
