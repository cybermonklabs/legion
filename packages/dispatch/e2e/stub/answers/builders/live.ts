/** Typed `/ws/live` builders and frame helpers (plan D10).
 *
 *  Every frame type comes from `@legion/contracts` (`dispatch-api-live.ts`, which its root
 *  re-exports) and `@legion/contracts/agent-stream`. Opening defaults come from `packages/contracts/fixtures/live/`,
 *  which `packages/envoy/internal/dispatch/api/delivery_live_diff_test.go` diffs against the Go
 *  server on every CI run. */

import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveFreshness,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DispatchEvent,
  LegionIssueResponse,
  LiveAgentFrame,
  LiveEnded,
  LiveError,
  LiveEventFrame,
  LiveEventsStart,
  LiveHeartbeat,
  LiveServerFrame,
  LiveView,
} from "@legion/contracts";
import type {
  AgentStreamFrame,
  AgentStreamReplay,
  AgentStreamResponder,
} from "@legion/contracts/agent-stream";

import agentFixture from "../../../../../contracts/fixtures/live/agent.json" with { type: "json" };
import eventsStartFixture from "../../../../../contracts/fixtures/live/events_start.json" with {
  type: "json",
};
import heartbeatFixture from "../../../../../contracts/fixtures/live/heartbeat.json" with {
  type: "json",
};
import legionSnapshotFixture from "../../../../../contracts/fixtures/live/legion_snapshot.json" with {
  type: "json",
};
import snapshotFixture from "../../../../../contracts/fixtures/live/snapshot.json" with {
  type: "json",
};
import { defineLiveBuilder } from "../answer";

export const DEFAULT_LIVE_HEARTBEAT: LiveHeartbeat = heartbeatFixture as LiveHeartbeat;

export const DEFAULT_OPENING_FRAMES: Readonly<Partial<Record<LiveView["kind"], LiveServerFrame>>> =
  {
    agent: agentFixture as LiveAgentFrame,
    events: eventsStartFixture as LiveEventsStart,
    timeline: snapshotFixture as unknown as DeliveryLiveSnapshot,
    legion: legionSnapshotFixture as unknown as DeliveryLiveSnapshot,
  };

const EMPTY_REVS: DeliveryLiveRevs = {
  items: {},
  maps: {},
  counts: {},
  fields: {},
};

const EMPTY_TIMING_TOTAL = {
  n: 0,
  median_minutes: null,
  p90_minutes: null,
  success: 0,
  failure: 0,
  cancelled: 0,
  success_rate: null,
};

const EMPTY_LEAD_TIME_TOTAL = {
  n: 0,
  median_minutes: null,
  p90_minutes: null,
  max_minutes: null,
};

const DEFAULT_PIPELINE_BODY: DeliveryPipelineResponse = {
  days: [],
  computed_at: "2026-01-01T00:00:00Z",
  pr_checks: {
    run: { days: [], total: EMPTY_TIMING_TOTAL },
    slowest_jobs: [],
    failing_jobs: [],
  },
  staging_e2e: null,
  staging_apply: null,
  production_apply: { job: "", days: [], total: EMPTY_TIMING_TOTAL },
  merge_to_production: { days: [], total: EMPTY_LEAD_TIME_TOTAL },
  opened_to_merge: { days: [], total: EMPTY_LEAD_TIME_TOTAL },
  targets: {
    deploys_per_day: 20,
    change_failure_rate: 0.05,
    merge_to_production_minutes: 45,
    opened_to_merge_median_minutes: 60,
    deploy_run_success_rate: 0.9,
    unowned_p0: 0,
  },
  freshness: {
    last_event_at: null,
    last_reconcile_at: null,
    last_error: null,
    unfetchable_count: 0,
  },
};

const DEFAULT_MEASURES_BODY: DeliveryMeasuresResponse = (
  snapshotFixture as unknown as { readonly body: { readonly measures: DeliveryMeasuresResponse } }
).body.measures;
const DEFAULT_LEGION_ISSUE_BODY: LegionIssueResponse = {
  issue: "CORE-1",
  project: "CORE",
  configured: false,
  state: null,
  read: null,
  runs_revision: 0,
};

/** Returns a fresh heartbeat frame matching `packages/contracts/fixtures/live/heartbeat.json`. */
export function liveHeartbeatFrame(): LiveHeartbeat {
  return { type: "heartbeat" };
}

/** Builds a typed `events_start` frame. `sub` is replaced by the page's subscription id on send. */
export function eventsStartFrame(
  overrides?: Partial<Omit<LiveEventsStart, "type">>
): LiveEventsStart {
  const base = eventsStartFixture as LiveEventsStart;
  return {
    type: "events_start",
    sub: overrides?.sub ?? base.sub,
    since: overrides?.since ?? base.since,
    replay_complete: overrides?.replay_complete ?? base.replay_complete,
  };
}

/** Builds a typed `event` frame for an `events` subscription. */
export function liveEventFrame(input: {
  readonly sub?: string;
  readonly id: string;
  readonly event: DispatchEvent;
}): LiveEventFrame {
  return {
    type: "event",
    sub: input.sub ?? "events-1",
    id: input.id,
    event: input.event,
  };
}

/** Builds a typed `agent` responder frame (`event: "responder"`). */
export function agentResponderFrame(
  data: AgentStreamResponder = { v: 1, responding: true },
  sub = "agent-1"
): LiveAgentFrame {
  return {
    type: "agent",
    sub,
    event: "responder",
    data,
  };
}

/** Builds a typed `agent` replay frame (`event: "replay"`). */
export function agentReplayFrame(data: AgentStreamReplay, sub = "agent-1"): LiveAgentFrame {
  return {
    type: "agent",
    sub,
    event: "replay",
    data,
  };
}

/** Builds a typed `agent` live turn frame (`event: "frame"`). */
export function agentStreamFrame(data: AgentStreamFrame, sub = "agent-1"): LiveAgentFrame {
  return {
    type: "agent",
    sub,
    event: "frame",
    data,
  };
}

/** Builds a typed delivery `snapshot` frame. */
export function liveSnapshotFrame<B extends DeliveryLiveBody>(input: {
  readonly sub?: string;
  readonly seq?: string;
  readonly changed_at?: string | null;
  readonly body: B;
  readonly revs?: DeliveryLiveRevs;
}): DeliveryLiveSnapshot {
  return {
    type: "snapshot",
    sub: input.sub ?? "sub-1",
    seq: input.seq ?? "1",
    changed_at: input.changed_at === undefined ? "2026-01-01T00:00:00Z" : input.changed_at,
    body: input.body,
    revs: input.revs ?? EMPTY_REVS,
  };
}

/** Builds a typed delivery `delta` frame. */
export function liveDeltaFrame(input: Omit<DeliveryLiveDelta, "type">): DeliveryLiveDelta {
  return {
    type: "delta",
    ...input,
  };
}

/** Builds a typed delivery `freshness` frame (not scoped to a subscription id). */
export function liveFreshnessFrame(
  input: Omit<DeliveryLiveFreshness, "type">
): DeliveryLiveFreshness {
  return {
    type: "freshness",
    ...input,
  };
}

/** Builds a typed `ended` frame. */
export function liveEndedFrame(reason: LiveEnded["reason"], sub = "sub-1"): LiveEnded {
  return {
    type: "ended",
    sub,
    reason,
  };
}

/** Builds a typed `error` frame. */
export function liveErrorFrame(input: Omit<LiveError, "type">): LiveError {
  return {
    type: "error",
    ...input,
  };
}

/** Returns a clone of `frame` carrying the page's subscription id `sub` on every frame kind that
 *  is subscription-scoped (`heartbeat` and `freshness` carry no `sub`). */
export function withSubscriptionId(frame: LiveServerFrame, sub: string): LiveServerFrame {
  if (frame.type === "heartbeat" || frame.type === "freshness") {
    return { ...frame };
  }
  return { ...frame, sub };
}

/** Typed `/ws/live` builder for the `events` view (defaults to `fixtures/live/events_start.json`). */
export const liveEvents = defineLiveBuilder({ name: "liveEvents", view: "events" }, [
  eventsStartFixture as LiveEventsStart,
]);

/** Typed `/ws/live` builder for the `agent` view (defaults to `fixtures/live/agent.json`). */
export const liveAgent = defineLiveBuilder({ name: "liveAgent", view: "agent" }, [
  agentFixture as LiveAgentFrame,
]);

/** Typed `/ws/live` builder for the `timeline` view (defaults to `fixtures/live/snapshot.json`). */
export const liveTimeline = defineLiveBuilder({ name: "liveTimeline", view: "timeline" }, [
  snapshotFixture as unknown as DeliveryLiveSnapshot,
]);

/** Typed `/ws/live` builder for the `legion` board view (defaults to `fixtures/live/legion_snapshot.json`). */
export const liveLegion = defineLiveBuilder({ name: "liveLegion", view: "legion" }, [
  legionSnapshotFixture as unknown as DeliveryLiveSnapshot,
]);

/** Typed `/ws/live` builder for the `pipeline` view. */
export const livePipeline = defineLiveBuilder({ name: "livePipeline", view: "pipeline" }, [
  liveSnapshotFrame({ sub: "pipeline-1", body: DEFAULT_PIPELINE_BODY }),
]);

/** Typed `/ws/live` builder for the `measures` view. */
export const liveMeasures = defineLiveBuilder({ name: "liveMeasures", view: "measures" }, [
  liveSnapshotFrame({ sub: "measures-1", body: DEFAULT_MEASURES_BODY }),
]);

/** Typed `/ws/live` builder for the `legion_issue` view. */
export const liveLegionIssue = defineLiveBuilder(
  { name: "liveLegionIssue", view: "legion_issue" },
  [liveSnapshotFrame({ sub: "legion-issue-1", body: DEFAULT_LEGION_ISSUE_BODY })]
);
