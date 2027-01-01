import { expect, test } from "bun:test";
import agent from "../fixtures/live/agent.json";
import ended from "../fixtures/live/ended.json";
import error from "../fixtures/live/error.json";
import event from "../fixtures/live/event.json";
import eventsStart from "../fixtures/live/events_start.json";
import legionAfter from "../fixtures/live/legion_after.json";
import legionDelta from "../fixtures/live/legion_delta.json";
import legionSnapshot from "../fixtures/live/legion_snapshot.json";
import subscribeAgent from "../fixtures/live/subscribe_agent.json";
import subscribeEvents from "../fixtures/live/subscribe_events.json";
import subscribeLegionIssue from "../fixtures/live/subscribe_legion_issue.json";
import unsubscribe from "../fixtures/live/unsubscribe.json";
import { AGENT_STREAM_PROTOCOL, type AgentStreamResponder } from "./agent-stream";
import {
  type AgentLiveView,
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  type DeliveryLiveDelta,
  type DeliveryLiveResume,
  type DeliveryLiveRevChanges,
  type DeliveryLiveRevs,
  type DeliveryLiveSnapshot,
  type DeliveryLiveView,
  type DispatchEvent,
  type EventsLiveResume,
  type EventsLiveView,
  type LiveAgentFrame,
  type LiveClientFrame,
  type LiveEnded,
  type LiveError,
  type LiveEventFrame,
  type LiveEventsStart,
  type LiveHeartbeat,
  type LiveServerFrame,
  type LiveSubscribe,
  type LiveUnsubscribe,
} from "./dispatch-api";
import type { LegionBoardResponse, LegionBoardTelemetry } from "./dispatch-api-v2";

function allOf<U extends string>() {
  return <const L extends readonly U[]>(
    list: L & ([Exclude<U, L[number]>] extends [never] ? unknown : never)
  ): L => list;
}

const SNAPSHOT_KEYS = allOf<keyof DeliveryLiveSnapshot>()([
  "type",
  "sub",
  "seq",
  "changed_at",
  "body",
  "revs",
]);
const DELTA_KEYS = allOf<keyof DeliveryLiveDelta>()([
  "type",
  "sub",
  "seq",
  "changed_at",
  "set",
  "items",
  "maps",
  "counts",
  "revs",
]);
const SERVER_FRAME_KEYS = {
  snapshot: SNAPSHOT_KEYS,
  delta: DELTA_KEYS,
  events_start: allOf<keyof LiveEventsStart>()(["type", "sub", "since", "replay_complete"]),
  event: allOf<keyof LiveEventFrame>()(["type", "sub", "id", "event"]),
  agent: allOf<keyof LiveAgentFrame>()(["type", "sub", "event", "data"]),
  ended: allOf<keyof LiveEnded>()(["type", "sub", "reason"]),
  error: allOf<keyof LiveError>()(["type", "sub", "code", "message"]),
  heartbeat: allOf<keyof LiveHeartbeat>()(["type", "round_trip_ms"]),
} satisfies Record<LiveServerFrame["type"], readonly string[]>;
const CLIENT_FRAME_KEYS = {
  subscribe: allOf<keyof LiveSubscribe>()(["type", "sub", "view", "resume"]),
  unsubscribe: allOf<keyof LiveUnsubscribe>()(["type", "sub"]),
} satisfies Record<LiveClientFrame["type"], readonly string[]>;
const DELIVERY_RESUME_KEYS = allOf<keyof DeliveryLiveResume>()(["seq", "revs"]);
const EVENTS_RESUME_KEYS = allOf<keyof EventsLiveResume>()(["since"]);
const AGENT_EVENTS = allOf<LiveAgentFrame["event"]>()(["responder", "replay", "frame"]);
const RESPONDER_KEYS = allOf<keyof AgentStreamResponder>()(["v", "responding"]);
const ENDED_REASONS = allOf<LiveEnded["reason"]>()(["behind", "dropped"]);
const EVENT_KEYS = allOf<
  Exclude<keyof DispatchEvent, "question_document" | "ask_question_document">
>()([
  "id",
  "issue_key",
  "artifact_id",
  "project",
  "seq",
  "type",
  "actor",
  "notify",
  "created_at",
  "payload",
  "trees",
]);
const REVS_KEYS = allOf<keyof DeliveryLiveRevs>()(["items", "maps", "counts", "fields"]);
const REV_CHANGE_KEYS = allOf<keyof DeliveryLiveRevChanges>()(["fields"]);
const LEGION_BOARD_KEYS = allOf<keyof LegionBoardResponse>()([
  "project",
  "header",
  "columns",
  "telemetry",
  "settings",
  "computed_at",
]);
const LEGION_WHOLE = allOf<Exclude<keyof LegionBoardResponse, "computed_at">>()([
  "project",
  "header",
  "columns",
  "telemetry",
  "settings",
]);
const LEGION_TELEMETRY_KEYS = allOf<keyof LegionBoardTelemetry>()([
  "state",
  "note",
  "window",
  "segments",
  "stages",
  "stage_stats",
  "type_summaries",
]);

const REVISION = /^[0-9a-f]{16}$/;

const sorted = (keys: readonly string[]) => [...keys].sort();
const keysOf = (value: object) => sorted(Object.keys(value));

test("a legion view's snapshot is the board's GET body with a revision for every field sent whole", () => {
  for (const frame of [legionSnapshot, legionAfter]) {
    expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
    expect(frame.type).toBe("snapshot");
    expect(frame.seq).toMatch(/^\d+$/);
    expect(keysOf(frame.body)).toEqual(sorted(LEGION_BOARD_KEYS));
    expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
    expect(frame.revs.items).toEqual({});
    expect(frame.revs.maps).toEqual({});
    expect(frame.revs.counts).toEqual({});
    expect(keysOf(frame.revs.fields)).toEqual(sorted(LEGION_WHOLE));
    const telemetry = frame.body.telemetry as LegionBoardTelemetry;
    expect(keysOf(telemetry)).toEqual(sorted(LEGION_TELEMETRY_KEYS));
    for (const row of [...telemetry.segments, ...telemetry.stages]) {
      expect(row.issue_key.startsWith(`${row.project}-`)).toBe(true);
    }
    for (const revision of Object.values(frame.revs.fields)) expect(revision).toMatch(REVISION);
  }
});

test("a legion view's delta sends whole each field that moved", () => {
  expect(keysOf(legionDelta)).toEqual(sorted(DELTA_KEYS));
  expect(legionDelta.type).toBe("delta");
  expect(legionDelta.seq).toMatch(/^\d+$/);
  expect(legionDelta.items).toEqual({});
  expect(legionDelta.maps).toEqual({});
  expect(legionDelta.counts).toEqual({});
  for (const field of Object.keys(legionDelta.set)) {
    expect(LEGION_WHOLE).toContain(field as (typeof LEGION_WHOLE)[number]);
  }
  expect(Object.keys(legionDelta.set).sort()).toEqual(["columns", "header", "telemetry"]);
  expect(keysOf(legionDelta.revs)).toEqual(sorted(REV_CHANGE_KEYS));
  expect(keysOf(legionDelta.revs.fields)).toEqual(keysOf(legionDelta.set));
  for (const revision of Object.values(legionDelta.revs.fields)) expect(revision).toMatch(REVISION);
});

// If this test fails because it is brittle, delete it.
test("an error frame names its code and its message", () => {
  expect(keysOf(error)).toEqual(sorted(SERVER_FRAME_KEYS.error));
  expect(error).toEqual({
    type: "error",
    sub: "legion-1",
    code: "LEGION_NOT_CONFIGURED",
    message:
      "this project has no Legion daemon; set one through PUT /api/v2/projects/{key}/legion/daemon",
  });
});

// If this test fails because it is brittle, delete it.
test("an events_start frame names the decimal id its subscription starts after and whether its replay covers the gap", () => {
  expect(keysOf(eventsStart)).toEqual(sorted(SERVER_FRAME_KEYS.events_start));
  expect(eventsStart.type).toBe("events_start");
  expect(eventsStart.since).toMatch(/^\d+$/);
  expect(typeof eventsStart.replay_complete).toBe("boolean");
});

// If this test fails because it is brittle, delete it.
test("an event frame carries the event's decimal id and the event itself", () => {
  expect(keysOf(event)).toEqual(sorted(SERVER_FRAME_KEYS.event));
  expect(event.type).toBe("event");
  expect(event.id).toBe(String(event.event.id));
  expect(keysOf(event.event)).toEqual(sorted(EVENT_KEYS));
});

// If this test fails because it is brittle, delete it.
test("an ended frame names its subscription and why Dispatch ended it", () => {
  expect(keysOf(ended)).toEqual(sorted(SERVER_FRAME_KEYS.ended));
  expect(ended.type).toBe("ended");
  expect(ENDED_REASONS).toContain(ended.reason as LiveEnded["reason"]);
});

// If this test fails because it is brittle, delete it.
test("an agent frame names its event, and its responder verdict is the one Dispatch writes", () => {
  expect(keysOf(agent)).toEqual(sorted(SERVER_FRAME_KEYS.agent));
  expect(agent.type).toBe("agent");
  expect(AGENT_EVENTS).toContain(agent.event as LiveAgentFrame["event"]);
  expect(agent.event).toBe("responder");
  expect(keysOf(agent.data)).toEqual(sorted(RESPONDER_KEYS));
  expect(agent.data).toEqual({ v: AGENT_STREAM_PROTOCOL, responding: true });
});

// If this test fails because it is brittle, delete it.
test("the page's frames carry every key of their types, and the socket reads each", () => {
  const legionIssueViewKeys = allOf<keyof Extract<DeliveryLiveView, { kind: "legion_issue" }>>()([
    "kind",
    "issue",
  ]);
  const eventsViewKeys = allOf<keyof EventsLiveView>()(["kind"]);
  const agentViewKeys = allOf<keyof AgentLiveView>()(["kind", "session_id"]);
  const subscribeKeys = sorted(CLIENT_FRAME_KEYS.subscribe);

  expect(keysOf(subscribeLegionIssue)).toEqual(subscribeKeys);
  expect(keysOf(subscribeLegionIssue.view)).toEqual(sorted(legionIssueViewKeys));
  expect(keysOf(subscribeLegionIssue.resume)).toEqual(sorted(DELIVERY_RESUME_KEYS));
  expect(keysOf(subscribeLegionIssue.resume.revs)).toEqual(sorted(REVS_KEYS));
  expect(keysOf(subscribeEvents)).toEqual(subscribeKeys);
  expect(keysOf(subscribeEvents.view)).toEqual(sorted(eventsViewKeys));
  expect(keysOf(subscribeEvents.resume)).toEqual(sorted(EVENTS_RESUME_KEYS));
  expect(keysOf(subscribeAgent)).toEqual(subscribeKeys.filter((key) => key !== "resume"));
  expect(keysOf(subscribeAgent.view)).toEqual(sorted(agentViewKeys));
  expect(keysOf(unsubscribe)).toEqual(sorted(CLIENT_FRAME_KEYS.unsubscribe));
});

test("an entry chunk is one /assets/index-*.js path and nothing else", () => {
  const matches = [
    "/assets/index-DlehwQaL.js",
    "/assets/index-a.js",
    "/assets/index-.js",
    "/assets/vendor-DlehwQaL.js",
    "/assets/index-a/b.js",
    "/assets/index-a.js?v=1",
    "1764470000000",
  ].map((path) => [path, DASHBOARD_ENTRY_CHUNK_PATTERN.test(path)]);
  expect(matches).toEqual([
    ["/assets/index-DlehwQaL.js", true],
    ["/assets/index-a.js", true],
    ["/assets/index-.js", false],
    ["/assets/vendor-DlehwQaL.js", false],
    ["/assets/index-a/b.js", false],
    ["/assets/index-a.js?v=1", false],
    ["1764470000000", false],
  ]);
});
