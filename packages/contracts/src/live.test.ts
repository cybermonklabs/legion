import { expect, test } from "bun:test";
import after from "../fixtures/live/after.json";
import agent from "../fixtures/live/agent.json";
import backlinkCount from "../fixtures/live/backlink-count.json";
import backlinkCountFirst from "../fixtures/live/backlink-count-first.json";
import subscribeBacklinkCount from "../fixtures/live/backlink-count-subscribe.json";
import delta from "../fixtures/live/delta.json";
import ended from "../fixtures/live/ended.json";
import error from "../fixtures/live/error.json";
import event from "../fixtures/live/event.json";
import eventsStart from "../fixtures/live/events_start.json";
import freshness from "../fixtures/live/freshness.json";
import legionDelta from "../fixtures/live/legion_delta.json";
import legionSnapshot from "../fixtures/live/legion_snapshot.json";
import snapshot from "../fixtures/live/snapshot.json";
import subscribeAgent from "../fixtures/live/subscribe_agent.json";
import subscribeEvents from "../fixtures/live/subscribe_events.json";
import subscribeTimeline from "../fixtures/live/subscribe_timeline.json";
import unsubscribe from "../fixtures/live/unsubscribe.json";
import { AGENT_STREAM_PROTOCOL, type AgentStreamResponder } from "./agent-stream";
import {
  type AgentLiveView,
  type BacklinkCountLiveView,
  DASHBOARD_ENTRY_CHUNK_PATTERN,
  type DeliveryLiveCounts,
  type DeliveryLiveDelta,
  type DeliveryLiveFreshness,
  type DeliveryLiveItemChanges,
  type DeliveryLiveList,
  type DeliveryLiveMap,
  type DeliveryLiveResume,
  type DeliveryLiveRevChanges,
  type DeliveryLiveRevs,
  type DeliveryLiveSnapshot,
  type DeliveryLiveView,
  type DeliveryTimelineWithMeasures,
  type DispatchEvent,
  type EventsLiveResume,
  type EventsLiveView,
  type LegionBoardResponse,
  type LegionBoardTelemetry,
  type LiveAgentFrame,
  type LiveBacklinkCount,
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
  freshness: allOf<keyof DeliveryLiveFreshness>()(["type", "freshness", "stale"]),
  events_start: allOf<keyof LiveEventsStart>()(["type", "sub", "since", "replay_complete"]),
  event: allOf<keyof LiveEventFrame>()(["type", "sub", "id", "event"]),
  agent: allOf<keyof LiveAgentFrame>()(["type", "sub", "event", "data"]),
  backlink_count: allOf<keyof LiveBacklinkCount>()(["type", "sub", "issue", "count"]),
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
const TIMELINE_KEYS = allOf<keyof DeliveryTimelineWithMeasures>()([
  "window",
  "prs",
  "waiting",
  "runs",
  "facet_counts",
  "color_counts",
  "components",
  "issue_titles",
  "freshness",
  "measures",
  "session_groups",
  "session_titles",
  "session_pr_counts",
]);
const REVS_KEYS = allOf<keyof DeliveryLiveRevs>()(["items", "maps", "counts", "fields"]);
const REV_CHANGE_KEYS = allOf<keyof DeliveryLiveRevChanges>()([
  "items",
  "maps",
  "counts",
  "fields",
]);
const ITEM_CHANGE_KEYS = allOf<keyof DeliveryLiveItemChanges<DeliveryLiveList>>()([
  "upsert",
  "remove",
]);
const LISTS = allOf<DeliveryLiveList>()(["prs", "runs", "session_groups"]);
const TIMELINE_MAPS = allOf<DeliveryLiveMap>()([
  "issue_titles",
  "session_titles",
  "session_pr_counts",
  "components",
]);
const COUNTS = allOf<DeliveryLiveCounts>()(["facet_counts", "color_counts"]);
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

function leaves(section: unknown, depth: number): unknown[] {
  if (depth === 0) return [section];
  return Object.values(section as Record<string, unknown>).flatMap((value) =>
    leaves(value, depth - 1)
  );
}

// If this test fails because it is brittle, delete it.
test("a snapshot frame is the timeline's GET body with a revision for every key it holds", () => {
  for (const frame of [snapshot, after]) {
    expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
    expect(frame.type).toBe("snapshot");
    expect(frame.seq).toMatch(/^\d+$/);
    expect(keysOf(frame.body)).toEqual(sorted(TIMELINE_KEYS));
    expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
    expect(keysOf(frame.revs.items)).toEqual(sorted(LISTS));
    expect(keysOf(frame.revs.maps)).toEqual(sorted(TIMELINE_MAPS));
    expect(keysOf(frame.revs.counts)).toEqual(sorted(COUNTS));
    for (const list of LISTS) {
      const ids = frame.body[list].map((item: { id: string | number }) => String(item.id));
      expect(sorted(ids)).toEqual(keysOf(frame.revs.items[list]));
    }
    for (const map of TIMELINE_MAPS) {
      expect(keysOf(frame.revs.maps[map])).toEqual(keysOf(frame.body[map]));
    }
    for (const counts of COUNTS) {
      expect(keysOf(frame.revs.counts[counts])).toEqual(keysOf(frame.body[counts]));
    }
    expect(keysOf(frame.revs.fields)).toEqual(["measures", "waiting", "window"]);
    for (const revision of [
      ...leaves(frame.revs.items, 2),
      ...leaves(frame.revs.maps, 2),
      ...leaves(frame.revs.counts, 3),
      ...leaves(frame.revs.fields, 1),
    ]) {
      expect(revision).toMatch(REVISION);
    }
  }
});

// If this test fails because it is brittle, delete it.
test("a delta frame carries lists by id, maps by key, counts two levels deep, and null for a key that left", () => {
  expect(keysOf(delta)).toEqual(sorted(DELTA_KEYS));
  expect(delta.type).toBe("delta");
  expect(delta.seq).toMatch(/^\d+$/);
  for (const [list, changes] of Object.entries(delta.items)) {
    expect(LISTS).toContain(list as DeliveryLiveList);
    expect(keysOf(changes)).toEqual(sorted(ITEM_CHANGE_KEYS));
  }
  for (const map of Object.keys(delta.maps)) {
    expect(TIMELINE_MAPS).toContain(map as (typeof TIMELINE_MAPS)[number]);
  }
  for (const counts of Object.keys(delta.counts)) {
    expect(COUNTS).toContain(counts as DeliveryLiveCounts);
  }
  for (const count of leaves(delta.counts, 3)) {
    expect(count === null || Number.isInteger(count)).toBe(true);
  }
  expect(delta.maps.issue_titles).toEqual({ "ACME-2": null });
  expect(delta.counts.facet_counts.author).toEqual({ hubot: null });
  expect(delta.items.prs.remove).toEqual(["acme/widgets#1", "acme/widgets#2"]);
  expect(Object.keys(delta.set).sort()).toEqual(["measures", "waiting", "window"]);

  for (const section of Object.keys(delta.revs)) {
    expect(REV_CHANGE_KEYS).toContain(section as keyof DeliveryLiveRevChanges);
  }
  for (const revision of [
    ...leaves(delta.revs.items, 2),
    ...leaves(delta.revs.maps, 2),
    ...leaves(delta.revs.counts, 3),
  ]) {
    expect(revision === null || REVISION.test(String(revision))).toBe(true);
  }
  for (const revision of leaves(delta.revs.fields, 1)) expect(revision).toMatch(REVISION);
});

test("a legion view's snapshot is the board's GET body with a revision for every field sent whole", () => {
  const frame = legionSnapshot;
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
  for (const revision of leaves(frame.revs.fields, 1)) expect(revision).toMatch(REVISION);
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
  expect(keysOf(legionDelta.revs.fields)).toEqual(keysOf(legionDelta.set));
  for (const revision of leaves(legionDelta.revs.fields, 1)) expect(revision).toMatch(REVISION);
});

// If this test fails because it is brittle, delete it.
test("an error frame names its code and its message", () => {
  expect(keysOf(error)).toEqual(sorted(SERVER_FRAME_KEYS.error));
  expect(error).toEqual({
    type: "error",
    sub: "timeline-1",
    code: "DELIVERY_NOT_CONFIGURED",
    message:
      "delivery is not configured; set delivery_settings through PUT /api/v2/settings/delivery",
  });
});

// If this test fails because it is brittle, delete it.
test("a freshness frame carries the freshness object a delivery body carries, and the stale sources", () => {
  expect(keysOf(freshness)).toEqual(sorted(SERVER_FRAME_KEYS.freshness));
  expect(freshness.type).toBe("freshness");
  expect(keysOf(freshness.freshness)).toEqual(keysOf(snapshot.body.freshness));
  for (const source of freshness.stale) expect(typeof source).toBe("string");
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

test("a backlink_count subscription's first frame names its subscription, its issue and its count; a notice names its subscription and its issue", () => {
  expect(keysOf(backlinkCountFirst)).toEqual(sorted(SERVER_FRAME_KEYS.backlink_count));
  expect(backlinkCountFirst.type).toBe("backlink_count");
  expect(backlinkCountFirst.issue).toBe(subscribeBacklinkCount.view.issue);
  expect(backlinkCountFirst.sub).toBe(subscribeBacklinkCount.sub);
  expect(Number.isInteger(backlinkCountFirst.count)).toBe(true);

  const noticeKeys = SERVER_FRAME_KEYS.backlink_count.filter((key) => key !== "count");
  expect(keysOf(backlinkCount)).toEqual(sorted(noticeKeys));
  expect(backlinkCount.type).toBe("backlink_count");
  expect(backlinkCount.issue).toBe(subscribeBacklinkCount.view.issue);
  expect(backlinkCount.sub).toBe(subscribeBacklinkCount.sub);
});

// If this test fails because it is brittle, delete it.
test("the page's frames carry every key of their types, and the socket reads each", () => {
  const timelineViewKeys = allOf<keyof Extract<DeliveryLiveView, { kind: "timeline" }>>()([
    "kind",
    "window",
    "query",
  ]);
  const eventsViewKeys = allOf<keyof EventsLiveView>()(["kind"]);
  const agentViewKeys = allOf<keyof AgentLiveView>()(["kind", "session_id"]);
  const backlinkCountViewKeys = allOf<keyof BacklinkCountLiveView>()(["kind", "issue"]);
  const subscribeKeys = sorted(CLIENT_FRAME_KEYS.subscribe);

  expect(keysOf(subscribeTimeline)).toEqual(subscribeKeys);
  expect(keysOf(subscribeTimeline.view)).toEqual(sorted(timelineViewKeys));
  expect(keysOf(subscribeTimeline.resume)).toEqual(sorted(DELIVERY_RESUME_KEYS));
  expect(keysOf(subscribeTimeline.resume.revs)).toEqual(sorted(REVS_KEYS));
  expect(keysOf(subscribeEvents)).toEqual(subscribeKeys);
  expect(keysOf(subscribeEvents.view)).toEqual(sorted(eventsViewKeys));
  expect(keysOf(subscribeEvents.resume)).toEqual(sorted(EVENTS_RESUME_KEYS));
  expect(keysOf(subscribeAgent)).toEqual(subscribeKeys.filter((key) => key !== "resume"));
  expect(keysOf(subscribeAgent.view)).toEqual(sorted(agentViewKeys));
  expect(keysOf(subscribeBacklinkCount)).toEqual(subscribeKeys.filter((key) => key !== "resume"));
  expect(keysOf(subscribeBacklinkCount.view)).toEqual(sorted(backlinkCountViewKeys));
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
