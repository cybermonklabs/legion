import type { ActivityUnknown } from "../activity-shell/activity-claims";

export interface ActivityQuery {
  readonly by: "issue";
  readonly from: string;
  readonly limit?: number;
  readonly offset?: number;
  readonly project: string;
  readonly root?: string;
  readonly state?: "stuck";
  readonly to: string;
}

export interface StuckCounts {
  readonly agents_at_work: number;
  readonly finished: number;
  readonly issues: number;
  readonly merged: number;
  readonly pulls: number;
}

export interface StuckWait {
  readonly ask: string | null;
  readonly issue: string | null;
  readonly kind: string;
  readonly label: string;
  readonly reason: string | null;
  readonly session: string | null;
  readonly since: string | null;
  readonly since_basis: string | null;
  readonly since_unknown: ActivityUnknown | null;
  readonly url: string | null;
}

export interface StuckActor {
  readonly basis: string | null;
  readonly kind: string;
  readonly label: string | null;
  readonly login: string | null;
  readonly reason: string | null;
  readonly session: string | null;
  readonly url: string | null;
}

export interface StuckLine {
  readonly blocked_by: string | null;
  readonly last_moved_at: string;
  readonly last_moved_by: string;
  readonly last_moved_reason: string | null;
  readonly next_actor: StuckActor;
  readonly waits_on: StuckWait;
}

export interface StuckPull {
  readonly issues: readonly string[];
  readonly line: StuckLine;
  readonly number: number;
  readonly repo: string;
  readonly title: string | null;
  readonly url: string;
}

export interface StuckRow {
  readonly line: StuckLine | null;
  readonly pulls: readonly StuckPull[];
}

export interface StuckFacts {
  readonly as_of: string;
  readonly counts: StuckCounts;
  readonly inactivity_ms: number;
  readonly lines: number;
  readonly notes: readonly string[];
}

export interface ActivityIssueRow {
  readonly key: string;
  readonly parent: string | null;
  readonly state: string;
  readonly stuck?: StuckRow | null;
  readonly title: string;
}

export interface ActivityTelemetry {
  readonly note: string | null;
  readonly state: string;
}

export interface ActivityStuckAnswer {
  readonly items: readonly ActivityIssueRow[];
  readonly limit: number;
  readonly offset: number;
  readonly stuck?: StuckFacts | null;
  readonly telemetry: ActivityTelemetry;
  readonly total: number | null;
  readonly total_unknown: ActivityUnknown | null;
  readonly window: { readonly from: string; readonly to: string };
}

export const ACTIVITY_ROUTE = "/api/v2/activity";

export const TELEMETRY_CONFIGURED = "configured";

declare module "@legion/contracts/dispatch-api-v2" {
  interface paths {
    "/api/v2/activity": {
      get: {
        parameters: { query?: ActivityQuery };
        responses: { 200: { content: { "application/json": ActivityStuckAnswer } } };
      };
    };
  }
}
