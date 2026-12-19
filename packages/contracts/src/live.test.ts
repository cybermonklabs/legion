import { expect, test } from "bun:test";
import after from "../fixtures/live/after.json";
import agent from "../fixtures/live/agent.json";
import agentsAfter from "../fixtures/live/agents_after.json";
import agentsDelta from "../fixtures/live/agents_delta.json";
import agentsSnapshot from "../fixtures/live/agents_snapshot.json";
import credentialRequestsAfter from "../fixtures/live/credential_requests_after.json";
import credentialRequestsDelta from "../fixtures/live/credential_requests_delta.json";
import credentialRequestsSnapshot from "../fixtures/live/credential_requests_snapshot.json";
import delta from "../fixtures/live/delta.json";
import ended from "../fixtures/live/ended.json";
import error from "../fixtures/live/error.json";
import event from "../fixtures/live/event.json";
import eventsStart from "../fixtures/live/events_start.json";
import freshness from "../fixtures/live/freshness.json";
import heartbeat from "../fixtures/live/heartbeat.json";
import inboxAfter from "../fixtures/live/inbox_after.json";
import inboxDelta from "../fixtures/live/inbox_delta.json";
import inboxSnapshot from "../fixtures/live/inbox_snapshot.json";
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
  type AgentsLiveBody,
  type AgentsLiveView,
  type CredentialRequestsLiveBody,
  type CredentialRequestsLiveView,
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
  DISPATCH_WEB_BROWSER_HEADER,
  DISPATCH_WEB_BUILD_HEADER,
  DISPATCH_WEB_READ_HEADER,
  DISPATCH_WEB_READ_KINDS,
  DISPATCH_WEB_TAB_HEADER,
  type DispatchEvent,
  type EventsLiveResume,
  type EventsLiveView,
  type InboxLiveBody,
  type InboxLiveView,
  type LegionBoardFacts,
  type LegionBoardResponse,
  LIVE_SOCKET_BUILD_RETIRED_CLOSE,
  LIVE_SOCKET_MAX_AGE_CLOSE,
  LIVE_SOCKET_MAX_AGE_MS,
  LIVE_SOCKET_MAX_SUBSCRIPTIONS,
  LIVE_SOCKET_MIN_AGE_MS,
  LIVE_SOCKET_WEB_BUILD_PARAM,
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
  type LiveView,
  WEB_SOCKET_BROWSER_PARAM,
  WEB_SOCKET_TAB_PARAM,
} from "./dispatch-api";

// The frames Dispatch sends, in fixtures/live, are written by the Dispatch server's own diff and
// event feed (TestTheLiveFixturesAreWhatTheDiffWrites, packages/envoy/internal/dispatch/api), so
// each is what the live socket sends; the page's own frames there are read by the socket's own
// decoding (TestTheClientLiveFixturesAreFramesTheSocketReads). These tests hold them to the Live*
// and DeliveryLive* contract key for key: each list below must name every key of its type, or the
// type check fails, so a key the contract gains or loses fails here until the server matches it.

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
  ended: allOf<keyof LiveEnded>()(["type", "sub", "reason"]),
  error: allOf<keyof LiveError>()(["type", "sub", "code", "message"]),
  heartbeat: allOf<keyof LiveHeartbeat>()(["type", "round_trip_ms"]),
} satisfies Record<LiveServerFrame["type"], readonly string[]>;
const CLIENT_FRAME_KEYS = {
  subscribe: allOf<keyof LiveSubscribe>()(["type", "sub", "view", "resume"]),
  unsubscribe: allOf<keyof LiveUnsubscribe>()(["type", "sub"]),
} satisfies Record<LiveClientFrame["type"], readonly string[]>;
const VIEW_KINDS = allOf<LiveView["kind"]>()([
  "timeline",
  "measures",
  "pipeline",
  "legion",
  "legion_issue",
  "events",
  "agent",
  "agents",
  "credential_requests",
  "inbox",
]);
const DELIVERY_RESUME_KEYS = allOf<keyof DeliveryLiveResume>()(["seq", "revs"]);
const EVENTS_RESUME_KEYS = allOf<keyof EventsLiveResume>()(["since"]);
const AGENT_EVENTS = allOf<LiveAgentFrame["event"]>()(["responder", "replay", "frame"]);
const RESPONDER_KEYS = allOf<keyof AgentStreamResponder>()(["v", "responding"]);
const ENDED_REASONS = allOf<LiveEnded["reason"]>()(["behind", "dropped"]);
const EVENT_KEYS = allOf<keyof DispatchEvent>()([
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
/** The frames that are not one subscription's: freshness goes to every subscriber of the socket,
 *  heartbeat to the socket itself. */
const SOCKET_WIDE: Partial<Record<LiveServerFrame["type"], true>> = {
  freshness: true,
  heartbeat: true,
};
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
const LISTS = allOf<DeliveryLiveList>()([
  "prs",
  "runs",
  "session_groups",
  "agents",
  "pending",
  "asks",
]);
/** The lists a timeline body holds. */
const TIMELINE_LISTS = allOf<Extract<DeliveryLiveList, keyof DeliveryTimelineWithMeasures>>()([
  "prs",
  "runs",
  "session_groups",
]);
const CREDENTIAL_REQUESTS_KEYS = allOf<keyof CredentialRequestsLiveBody>()([
  "pending",
  "total",
  "broker",
]);
/** A credential_requests view's fields sent whole: every field but its list. */
const CREDENTIAL_REQUESTS_WHOLE = allOf<
  Exclude<keyof CredentialRequestsLiveBody, DeliveryLiveList>
>()(["total", "broker"]);
const BROKER_ANSWERS = allOf<CredentialRequestsLiveBody["broker"]>()([
  "answered",
  "unavailable",
  "none",
]);
const INBOX_KEYS = allOf<keyof InboxLiveBody>()(["asks", "total"]);
/** An inbox view's fields sent whole: every field but its list. */
const INBOX_WHOLE = allOf<Exclude<keyof InboxLiveBody, DeliveryLiveList>>()(["total"]);
const AGENTS_KEYS = allOf<keyof AgentsLiveBody>()([
  "agents",
  "total",
  "complete",
  "listener",
  "last_seen",
  "last_activity",
  "open_asks",
  "tmux_place",
]);
/** An agents view's seen maps, sent entry by entry. */
const AGENTS_MAPS = allOf<Extract<DeliveryLiveMap, keyof AgentsLiveBody>>()([
  "last_seen",
  "last_activity",
  "open_asks",
  "tmux_place",
]);
/** An agents view's fields sent whole: every field but its list and its maps. */
const AGENTS_WHOLE = allOf<Exclude<keyof AgentsLiveBody, DeliveryLiveList | DeliveryLiveMap>>()([
  "total",
  "complete",
  "listener",
]);
const LISTENER_ANSWERS = allOf<AgentsLiveBody["listener"]>()([
  "answered",
  "refilling",
  "unreachable",
]);
/** Each list view's fixtures, with its body's keys, its one list and the field that list is keyed
 *  by, the maps it sends entry by entry, and its fields sent whole. */
const LIST_VIEWS = [
  {
    kind: "agents",
    keys: AGENTS_KEYS,
    list: "agents",
    id: "session_id",
    maps: AGENTS_MAPS,
    whole: AGENTS_WHOLE,
    snapshot: agentsSnapshot,
    delta: agentsDelta,
    after: agentsAfter,
  },
  {
    kind: "credential_requests",
    keys: CREDENTIAL_REQUESTS_KEYS,
    list: "pending",
    id: "record_id",
    maps: [],
    whole: CREDENTIAL_REQUESTS_WHOLE,
    snapshot: credentialRequestsSnapshot,
    delta: credentialRequestsDelta,
    after: credentialRequestsAfter,
  },
  {
    kind: "inbox",
    keys: INBOX_KEYS,
    list: "asks",
    id: "id",
    maps: [],
    whole: INBOX_WHOLE,
    snapshot: inboxSnapshot,
    delta: inboxDelta,
    after: inboxAfter,
  },
] as const;
/** The maps a timeline body holds, and the one a Legion board's does. */
const TIMELINE_MAPS = allOf<Extract<DeliveryLiveMap, keyof DeliveryTimelineWithMeasures>>()([
  "issue_titles",
  "session_titles",
  "session_pr_counts",
  "components",
]);
const LEGION_MAPS = allOf<Extract<DeliveryLiveMap, keyof LegionBoardResponse>>()(["issues"]);
const MAPS = allOf<DeliveryLiveMap>()([
  "issue_titles",
  "session_titles",
  "session_pr_counts",
  "components",
  "issues",
  "last_seen",
  "last_activity",
  "open_asks",
  "tmux_place",
]);
const COUNTS = allOf<DeliveryLiveCounts>()(["facet_counts", "color_counts"]);
const LEGION_BOARD_KEYS = allOf<keyof LegionBoardResponse>()([
  "project",
  "header",
  "columns",
  "issues",
  "settings",
  "computed_at",
]);
/** A Legion board's fields sent whole: every field but its map and its computed_at. */
const LEGION_WHOLE = allOf<Exclude<keyof LegionBoardResponse, DeliveryLiveMap | "computed_at">>()([
  "project",
  "header",
  "columns",
  "settings",
]);
const LEGION_FACTS_KEYS = allOf<keyof LegionBoardFacts>()([
  "opened_at",
  "closed_at",
  "hours_by_phase",
  "work_hours",
  "review_rounds",
  "root_key",
  "tree_depth",
  "slot_hours",
  "waiting_reason",
  "work_first_at",
  "work_last_at",
  "updated_at",
  "as_of",
  "growth",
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

test("a snapshot frame is the timeline's GET body with a revision for every key it holds", () => {
  for (const frame of [snapshot, after]) {
    expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
    expect(frame.type).toBe("snapshot");
    expect(frame.seq).toMatch(/^\d+$/);
    expect(keysOf(frame.body)).toEqual(sorted(TIMELINE_KEYS));
    expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
    expect(keysOf(frame.revs.items)).toEqual(sorted(TIMELINE_LISTS));
    expect(keysOf(frame.revs.maps)).toEqual(sorted(TIMELINE_MAPS));
    expect(keysOf(frame.revs.counts)).toEqual(sorted(COUNTS));
    for (const list of TIMELINE_LISTS) {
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

test("a delta frame carries lists by id, maps by key, counts two levels deep, and null for a key that left", () => {
  expect(keysOf(delta)).toEqual(sorted(DELTA_KEYS));
  expect(delta.type).toBe("delta");
  expect(delta.seq).toMatch(/^\d+$/);
  for (const [list, changes] of Object.entries(delta.items)) {
    expect(TIMELINE_LISTS).toContain(list as (typeof TIMELINE_LISTS)[number]);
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
  // octocat's count holds at 2 (#1 left, #4 merged), so only hubot's, which fell to none, is sent.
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

test("a legion view's snapshot is the board's GET body with a revision for every issues entry and every field sent whole", () => {
  const frame = legionSnapshot;
  expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
  expect(frame.type).toBe("snapshot");
  expect(frame.seq).toMatch(/^\d+$/);
  expect(keysOf(frame.body)).toEqual(sorted(LEGION_BOARD_KEYS));
  expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
  // The board has no list and no count map: its one map is its issues, by issue key.
  expect(frame.revs.items).toEqual({});
  expect(frame.revs.counts).toEqual({});
  for (const map of Object.keys(frame.revs.maps)) expect(MAPS).toContain(map as DeliveryLiveMap);
  expect(keysOf(frame.revs.maps)).toEqual(sorted(LEGION_MAPS));
  expect(keysOf(frame.revs.maps.issues)).toEqual(keysOf(frame.body.issues));
  expect(keysOf(frame.revs.fields)).toEqual(sorted(LEGION_WHOLE));
  const issues = frame.body.issues as NonNullable<LegionBoardResponse["issues"]>;
  for (const entry of Object.values(issues)) {
    expect(keysOf(entry)).toEqual(sorted(LEGION_FACTS_KEYS));
    // An entry whose values grow carries the moment they are of and how fast each grows; one
    // whose values stand carries null for both.
    expect(entry.as_of === null).toBe(entry.growth === null);
  }
  // This fixture holds an entry of each kind: growing, standing open, and closed.
  expect(Object.values(issues).some((entry) => entry.growth !== null)).toBe(true);
  expect(
    Object.values(issues).some((entry) => entry.growth === null && entry.closed_at === null)
  ).toBe(true);
  expect(Object.values(issues).some((entry) => entry.closed_at !== null)).toBe(true);
  for (const revision of [...leaves(frame.revs.maps, 2), ...leaves(frame.revs.fields, 1)]) {
    expect(revision).toMatch(REVISION);
  }
});

test("a legion view's delta sends an issues entry whole when its stored row moved, null for one that left, and the fields that moved", () => {
  expect(keysOf(legionDelta)).toEqual(sorted(DELTA_KEYS));
  expect(legionDelta.type).toBe("delta");
  expect(legionDelta.seq).toMatch(/^\d+$/);
  expect(legionDelta.items).toEqual({});
  expect(legionDelta.counts).toEqual({});
  for (const map of Object.keys(legionDelta.maps)) {
    expect(MAPS).toContain(map as DeliveryLiveMap);
    expect(LEGION_MAPS).toContain(map as (typeof LEGION_MAPS)[number]);
  }
  for (const field of Object.keys(legionDelta.set)) {
    expect(LEGION_WHOLE).toContain(field as (typeof LEGION_WHOLE)[number]);
  }
  const sent = legionDelta.maps.issues as NonNullable<DeliveryLiveDelta["maps"]["issues"]>;
  for (const entry of Object.values(sent)) {
    if (entry !== null) expect(keysOf(entry)).toEqual(sorted(LEGION_FACTS_KEYS));
  }
  // This fixture's change moves one of each: ACME-3 took a slot, so its card moved and its stored
  // row was written again; ACME-4's row went, the oldest the board served, so the header moved;
  // and ACME-2's open values only grew with the clock, so its entry is not sent.
  expect(Object.keys(sent).sort()).toEqual(["ACME-3", "ACME-4"]);
  expect(sent["ACME-4"]).toBeNull();
  expect(sent["ACME-3"]?.growth).not.toBeNull();
  expect(Object.keys(legionDelta.set).sort()).toEqual(["columns", "header"]);
  // The header the delta sends carries the cursor's age of the recompute that sent it, though
  // the age alone sends nothing.
  expect(Object.keys(legionDelta.set.header)).toContain("facts_cursor_age_seconds");

  expect(keysOf(legionDelta.revs.maps.issues)).toEqual(keysOf(sent));
  expect(keysOf(legionDelta.revs.fields)).toEqual(keysOf(legionDelta.set));
  for (const revision of leaves(legionDelta.revs.maps, 2)) {
    expect(revision === null || REVISION.test(String(revision))).toBe(true);
  }
  for (const revision of leaves(legionDelta.revs.fields, 1)) expect(revision).toMatch(REVISION);
});

/** The rows a frame's JSON object holds under member, a body's list or a list's upserts, read by
 *  member name: each list view keys its rows by a field of its own. */
function rowsOf(object: unknown, member: string): readonly Record<string, unknown>[] {
  return (
    (object as Record<string, readonly Record<string, unknown>[] | null> | undefined)?.[member] ??
    []
  );
}

test("every list the contract names is a timeline list or a list view's one list", () => {
  expect(sorted([...TIMELINE_LISTS, ...LIST_VIEWS.map((view) => view.list)])).toEqual(
    sorted(LISTS)
  );
});

test("a list view's snapshot is its body with a revision for every row, by the row's id field, for every entry of each map, and for each field sent whole", () => {
  for (const view of LIST_VIEWS) {
    for (const raw of [view.snapshot, view.after]) {
      const frame = raw as unknown as DeliveryLiveSnapshot;
      expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
      expect(frame.type).toBe("snapshot");
      // A list view counts its own subscription's frames and reads no change log.
      expect(frame.seq).toBe("1");
      expect(frame.changed_at).toBeNull();
      expect(keysOf(frame.body)).toEqual(sorted(view.keys));
      expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
      expect(keysOf(frame.revs.items)).toEqual([view.list]);
      expect(keysOf(frame.revs.maps)).toEqual(sorted(view.maps));
      for (const map of view.maps) {
        expect(keysOf(frame.revs.maps[map] ?? {})).toEqual(
          keysOf((frame.body as unknown as Readonly<Record<string, object>>)[map] ?? {})
        );
      }
      expect(frame.revs.counts).toEqual({});
      expect(keysOf(frame.revs.fields)).toEqual(sorted(view.whole));
      const rows = rowsOf(frame.body, view.list);
      expect(sorted(rows.map((row) => String(row[view.id])))).toEqual(
        keysOf(frame.revs.items[view.list] ?? {})
      );
      // Every row of the fixture is within the view's bound, so the count is the rows'.
      expect((frame.body as { readonly total: number }).total).toBe(rows.length);
      for (const revision of [
        ...leaves(frame.revs.items, 2),
        ...leaves(frame.revs.maps, 2),
        ...leaves(frame.revs.fields, 1),
      ]) {
        expect(revision).toMatch(REVISION);
      }
    }
  }
  for (const frame of [credentialRequestsSnapshot, credentialRequestsAfter]) {
    expect(BROKER_ANSWERS).toContain(frame.body.broker as CredentialRequestsLiveBody["broker"]);
  }
  // An agents view's seen maps name the sessions of its rows alone: last_seen and open_asks each
  // of them, last_activity and tmux_place those that have one.
  for (const frame of [agentsSnapshot, agentsAfter]) {
    const body = frame.body as unknown as AgentsLiveBody;
    expect(LISTENER_ANSWERS).toContain(body.listener);
    const ids = sorted(body.agents.map((row) => row.session_id));
    expect(keysOf(body.last_seen)).toEqual(ids);
    expect(keysOf(body.open_asks)).toEqual(ids);
    for (const map of [body.last_activity, body.tmux_place]) {
      for (const id of Object.keys(map)) expect(ids).toContain(id);
    }
  }
});

test("a list view's delta sends each row that came or moved whole, in its body's order, the ids that left, each map entry that moved, and the fields that moved", () => {
  for (const view of LIST_VIEWS) {
    const frame = view.delta as unknown as DeliveryLiveDelta;
    expect(keysOf(frame)).toEqual(sorted(DELTA_KEYS));
    expect(frame.type).toBe("delta");
    expect(frame.seq).toBe("2");
    expect(frame.changed_at).toBeNull();
    expect(keysOf(frame.items)).toEqual([view.list]);
    for (const map of Object.keys(frame.maps)) {
      expect(view.maps).toContain(map as (typeof view.maps)[number]);
    }
    expect(keysOf(frame.revs.maps ?? {})).toEqual(keysOf(frame.maps));
    expect(frame.counts).toEqual({});
    for (const field of Object.keys(frame.set)) {
      expect(view.whole).toContain(field as (typeof view.whole)[number]);
    }
    const changes = frame.items[view.list];
    expect(keysOf(changes ?? {})).toEqual(sorted(ITEM_CHANGE_KEYS));
    const upserted = rowsOf(changes, "upsert").map((row) => String(row[view.id]));
    const removed = changes?.remove ?? [];
    const after = rowsOf((view.after as unknown as DeliveryLiveSnapshot).body, view.list).map(
      (row) => String(row[view.id])
    );
    expect(upserted).toEqual(after.filter((id) => upserted.includes(id)));
    for (const id of removed) expect(after).not.toContain(id);
    const revs = frame.revs.items?.[view.list] ?? {};
    expect(keysOf(revs)).toEqual(sorted([...upserted, ...removed]));
    for (const id of removed) expect(revs[id]).toBeNull();
    for (const id of upserted) expect(revs[id]).toMatch(REVISION);
    expect(keysOf(frame.revs.fields ?? {})).toEqual(keysOf(frame.set));
  }
  // The fixtures' changes: a credential request expired and moved after the pending ones, two
  // were asked, an expired one was dismissed, and the count moved; on the Inbox an ask took a new
  // reply, which puts it first, a question was asked, and an answered ask left.
  expect(credentialRequestsDelta.items.pending.upsert.map((row) => row.record_id)).toEqual([
    "e1d9c6b3-7a4f-4d2e-9b8c-5f3a1e7d2c84",
    "c4e7b2a9-8f1d-4c3b-a6e5-2d8f4b7c1e63",
    "5c8e1a7d-2b4f-4e6a-8d1c-3f9b2a7e5d10",
  ]);
  expect(credentialRequestsDelta.items.pending.upsert.map((row) => row.state)).toEqual([
    "pending",
    "pending",
    "expired",
  ]);
  expect(credentialRequestsDelta.items.pending.remove).toEqual([
    "9a3d5f7b-6e2c-4a8d-b1f4-7c6e8d2a9b35",
  ]);
  expect(credentialRequestsDelta.set).toEqual({ total: 4 });
  expect(inboxDelta.items.asks.upsert.map((row) => row.id)).toEqual([
    "3e4f5a6b-7c8d-4e9f-8a1b-2c3d4e5f6a7b",
    "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c",
  ]);
  expect(inboxDelta.items.asks.remove).toEqual(["1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"]);
  expect(inboxDelta.set).toEqual({});
  // On the roster a session started and one ended, and a session whose row stood sent a heartbeat
  // and had its ask answered: two entries of its, and no row.
  const [sessionA, sessionB, , sessionD] = [
    "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
    "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e",
    "2c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f",
    "3d4e5f6a-7b8c-4d9e-bf0a-2b3c4d5e6f7a",
  ] as const;
  expect(agentsDelta.items.agents.upsert.map((row) => row.session_id)).toEqual([sessionD]);
  expect(agentsDelta.items.agents.remove).toEqual([sessionB]);
  expect(keysOf(agentsDelta.maps.last_seen)).toEqual(sorted([sessionA, sessionB, sessionD]));
  expect(agentsDelta.maps.open_asks).toEqual({ [sessionA]: 0, [sessionB]: null, [sessionD]: 0 });
  expect(keysOf(agentsDelta.maps.tmux_place)).toEqual([sessionD]);
  expect(agentsDelta.set).toEqual({});
});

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

test("a heartbeat without a round-trip sample remains readable", () => {
  expect(heartbeat).toEqual({ type: "heartbeat" });
});

test("a freshness frame carries the freshness object a delivery body carries, and the stale sources", () => {
  expect(keysOf(freshness)).toEqual(sorted(SERVER_FRAME_KEYS.freshness));
  expect(freshness.type).toBe("freshness");
  expect(keysOf(freshness.freshness)).toEqual(keysOf(snapshot.body.freshness));
  for (const source of freshness.stale) expect(typeof source).toBe("string");
});

test("an events_start frame names the decimal id its subscription starts after and whether its replay covers the gap", () => {
  expect(keysOf(eventsStart)).toEqual(sorted(SERVER_FRAME_KEYS.events_start));
  expect(eventsStart.type).toBe("events_start");
  expect(eventsStart.since).toMatch(/^\d+$/);
  expect(typeof eventsStart.replay_complete).toBe("boolean");
});

test("an event frame carries the event's decimal id and the event itself", () => {
  expect(keysOf(event)).toEqual(sorted(SERVER_FRAME_KEYS.event));
  expect(event.type).toBe("event");
  expect(event.id).toBe(String(event.event.id));
  expect(keysOf(event.event)).toEqual(sorted(EVENT_KEYS));
});

test("an ended frame names its subscription and why Dispatch ended it", () => {
  expect(keysOf(ended)).toEqual(sorted(SERVER_FRAME_KEYS.ended));
  expect(ended.type).toBe("ended");
  expect(ENDED_REASONS).toContain(ended.reason as LiveEnded["reason"]);
});

test("an agent frame names its event, and its responder verdict is the one Dispatch writes", () => {
  expect(keysOf(agent)).toEqual(sorted(SERVER_FRAME_KEYS.agent));
  expect(agent.type).toBe("agent");
  expect(AGENT_EVENTS).toContain(agent.event as LiveAgentFrame["event"]);
  // Replay and live output data come from the session. Dispatch writes the responder verdict.
  expect(agent.event).toBe("responder");
  expect(keysOf(agent.data)).toEqual(sorted(RESPONDER_KEYS));
  expect(agent.data).toEqual({ v: AGENT_STREAM_PROTOCOL, responding: true });
});

test("every frame names its type, and every frame of one subscription names the subscription", () => {
  for (const [type, keys] of Object.entries({ ...SERVER_FRAME_KEYS, ...CLIENT_FRAME_KEYS })) {
    expect(keys).toContain("type");
    if (SOCKET_WIDE[type as LiveServerFrame["type"]] !== true) expect(keys).toContain("sub");
  }
  for (const list of [
    ...Object.values(SERVER_FRAME_KEYS),
    ...Object.values(CLIENT_FRAME_KEYS),
    VIEW_KINDS,
    AGENT_EVENTS,
    ENDED_REASONS,
  ]) {
    expect(new Set(list).size).toBe(list.length);
  }
});

test("a resume's keys tell a delivery view's resume from an events view's", () => {
  // Dispatch refuses a resume whose shape is not its view's kind, so the two share no key.
  for (const key of DELIVERY_RESUME_KEYS) expect(EVENTS_RESUME_KEYS).not.toContain(key);
});

test("the page's frames carry every key of their types, and the socket reads each", () => {
  const timelineViewKeys = allOf<keyof Extract<DeliveryLiveView, { kind: "timeline" }>>()([
    "kind",
    "window",
    "query",
  ]);
  const eventsViewKeys = allOf<keyof EventsLiveView>()(["kind"]);
  const agentViewKeys = allOf<keyof AgentLiveView>()(["kind", "session_id"]);
  // A list view names its kind and nothing else, but an agents view, which names its scope, the
  // states read's query or every session, and may name seen.
  expect(allOf<keyof CredentialRequestsLiveView>()(["kind"])).toEqual(["kind"]);
  expect(allOf<keyof InboxLiveView>()(["kind"])).toEqual(["kind"]);
  expect(
    allOf<keyof Extract<AgentsLiveView, { query: string }>>()(["kind", "query", "seen"])
  ).toEqual(["kind", "query", "seen"]);
  expect(allOf<keyof Extract<AgentsLiveView, { all: true }>>()(["kind", "all", "seen"])).toEqual([
    "kind",
    "all",
    "seen",
  ]);
  const subscribeKeys = sorted(CLIENT_FRAME_KEYS.subscribe);

  expect(keysOf(subscribeTimeline)).toEqual(subscribeKeys);
  expect(keysOf(subscribeTimeline.view)).toEqual(sorted(timelineViewKeys));
  expect(keysOf(subscribeTimeline.resume)).toEqual(sorted(DELIVERY_RESUME_KEYS));
  expect(keysOf(subscribeTimeline.resume.revs)).toEqual(sorted(REVS_KEYS));
  expect(keysOf(subscribeEvents)).toEqual(subscribeKeys);
  expect(keysOf(subscribeEvents.view)).toEqual(sorted(eventsViewKeys));
  expect(keysOf(subscribeEvents.resume)).toEqual(sorted(EVENTS_RESUME_KEYS));
  // An agent view takes no resume.
  expect(keysOf(subscribeAgent)).toEqual(subscribeKeys.filter((key) => key !== "resume"));
  expect(keysOf(subscribeAgent.view)).toEqual(sorted(agentViewKeys));
  expect(keysOf(unsubscribe)).toEqual(sorted(CLIENT_FRAME_KEYS.unsubscribe));
});

// The values themselves, not a range: the server, the page and the e2e probe read these, and a
// change to any of them is a change to the wire both sides must ship together.
test("a socket ends at an age between thirty minutes and an hour, closing 4001, and holds 64 subscriptions", () => {
  expect(LIVE_SOCKET_MIN_AGE_MS).toBe(30 * 60 * 1000);
  expect(LIVE_SOCKET_MAX_AGE_MS).toBe(60 * 60 * 1000);
  // An application code, apart from 4000, the page's own close of a silent socket.
  expect(LIVE_SOCKET_MAX_AGE_CLOSE).toBe(4001);
  expect(LIVE_SOCKET_MAX_SUBSCRIPTIONS).toBe(64);
});

// A page names its build on every request and on its live socket, and Dispatch ends the socket of
// a retired build with its own code, apart from 4000 and 4001, which the page answers with Reload
// rather than a reconnect. The server, the page and the e2e rows read these.
test("a page names its build in Dispatch-Web-Build and web_build, and a retired build's socket closes 4002", () => {
  expect(DISPATCH_WEB_BUILD_HEADER).toBe("Dispatch-Web-Build");
  expect(LIVE_SOCKET_WEB_BUILD_PARAM).toBe("web_build");
  expect(LIVE_SOCKET_BUILD_RETIRED_CLOSE).toBe(4002);
});

// A page names its browser, its tab and the purpose of each request beside its build: in headers
// on every request, and in query parameters on its two sockets, /ws/live and /ws/doc, since a
// browser sets no header on a websocket. Dispatch writes each on the request's line and grants
// nothing by it. The server, the page and the e2e rows read these.
test("a page names its browser, its tab and its read in Dispatch-Web-* headers and its sockets' web_* parameters", () => {
  expect(DISPATCH_WEB_BROWSER_HEADER).toBe("Dispatch-Web-Browser");
  expect(DISPATCH_WEB_TAB_HEADER).toBe("Dispatch-Web-Tab");
  expect(DISPATCH_WEB_READ_HEADER).toBe("Dispatch-Web-Read");
  expect(DISPATCH_WEB_READ_KINDS).toEqual(["initial", "interactive", "background", "write"]);
  expect(WEB_SOCKET_BROWSER_PARAM).toBe("web_browser");
  expect(WEB_SOCKET_TAB_PARAM).toBe("web_tab");
});

// A page names its build by its entry chunk, the path the build registry records: one pattern,
// which the server's retirement and the page's build check both read.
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
