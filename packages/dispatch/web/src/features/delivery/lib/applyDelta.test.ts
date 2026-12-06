import { expect, test } from "bun:test";
import type { AgentsLiveBody, CredentialRequestsLiveBody, InboxLiveBody } from "@legion/contracts";
import after from "../../../../../../contracts/fixtures/live/after.json";
import agentsAfter from "../../../../../../contracts/fixtures/live/agents_after.json";
import agentsDelta from "../../../../../../contracts/fixtures/live/agents_delta.json";
import agentsSnapshot from "../../../../../../contracts/fixtures/live/agents_snapshot.json";
import credentialRequestsAfter from "../../../../../../contracts/fixtures/live/credential_requests_after.json";
import credentialRequestsDelta from "../../../../../../contracts/fixtures/live/credential_requests_delta.json";
import credentialRequestsSnapshot from "../../../../../../contracts/fixtures/live/credential_requests_snapshot.json";
import delta from "../../../../../../contracts/fixtures/live/delta.json";
import inboxAfter from "../../../../../../contracts/fixtures/live/inbox_after.json";
import inboxDelta from "../../../../../../contracts/fixtures/live/inbox_delta.json";
import inboxSnapshot from "../../../../../../contracts/fixtures/live/inbox_snapshot.json";
import snapshot from "../../../../../../contracts/fixtures/live/snapshot.json";
import type {
  AgentStateRow,
  CredentialPendingRow,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryPR,
  DeliveryRun,
  DeliverySessionGroup,
  DeliveryTimelineWithMeasures,
  InboxRow,
} from "../../../api/types";
import { applyDelta, applyRevs, KEYS, ORDERS } from "./applyDelta";

function pr(number: number, mergedAt: string, title = `feat: change ${number}`): DeliveryPR {
  return {
    additions: null,
    author: "octocat",
    components: [],
    created_at: mergedAt,
    deletions: null,
    deploy_run: null,
    deployed_at: null,
    deployed_status: "waiting",
    first_commit_at: null,
    id: `acme/widgets#${number}`,
    issue: null,
    issue_title: null,
    merged_at: mergedAt,
    number,
    parent_agent: null,
    partial: false,
    priority: null,
    priority_from: null,
    repo: "acme/widgets",
    rework: false,
    sessions: [],
    title,
    unfetchable_reason: null,
    url: `https://github.com/acme/widgets/pull/${number}`,
  };
}

function run(id: number, headAt: string): DeliveryRun {
  return {
    completed_at: null,
    conclusion: null,
    failed_jobs: [],
    head_at: headAt,
    head_sha: `${id}`.padStart(40, "0"),
    id,
    production: null,
    prs: [],
    root_failing_job: null,
    started_at: headAt,
    url: `https://github.com/acme/widgets/actions/runs/${id}`,
  };
}

function group(id: string, name: string): DeliverySessionGroup {
  const actor = { id: "alice@example.com", kind: "user" } as const;
  return {
    created_at: "2026-10-01T00:00:00Z",
    created_by: actor,
    id,
    name,
    sessions: [],
    updated_at: "2026-10-01T00:00:00Z",
    updated_by: actor,
  };
}

const body = {
  window: { from: "2026-10-01T00:00:00Z", to: "2026-10-03T00:00:00Z" },
  prs: [pr(1, "2026-10-01T01:00:00Z"), pr(2, "2026-10-01T02:00:00Z")],
  waiting: [{ merged_at: "2026-09-30T21:00:00Z", deployed_at: null }],
  runs: [run(7, "2026-10-01T03:00:00Z")],
  facet_counts: { repo: { "acme/widgets": 2 }, author: { octocat: 2 } },
  color_counts: { repo: { "acme/widgets": 2 } },
  components: { "ACME/api": { title: "api", parent: null } },
  issue_titles: { "ACME-1": "First issue" },
  session_groups: [group("g2", "Reviewers"), group("g1", "planners")],
  session_titles: { "s-1": "Session s-1" },
  session_pr_counts: { "s-1": 2 },
} as unknown as DeliveryTimelineWithMeasures;

const noChange: DeliveryLiveDelta = {
  type: "delta",
  sub: "timeline-1",
  seq: "2",
  changed_at: null,
  set: {},
  items: {},
  maps: {},
  counts: {},
  revs: {},
};

test("an upsert replaces the item with its id and keeps the server's order", () => {
  // #2 retitled, #3 merged between #1 and #2 (a fraction the server writes with fewer digits sorts
  // by its instant, not its text), and a run whose head is older than run 7's.
  const next = applyDelta(body, {
    ...noChange,
    items: {
      prs: {
        upsert: [pr(2, "2026-10-01T02:00:00Z", "feat: renamed"), pr(3, "2026-10-01T01:30:00.5Z")],
        remove: [],
      },
      runs: { upsert: [run(8, "2026-10-01T02:59:00Z")], remove: [] },
      session_groups: { upsert: [group("g0", "planners"), group("g3", "Agents")], remove: [] },
    },
  });
  expect((next.prs ?? []).map((item) => [item.id, item.title])).toEqual([
    ["acme/widgets#1", "feat: change 1"],
    ["acme/widgets#3", "feat: change 3"],
    ["acme/widgets#2", "feat: renamed"],
  ]);
  expect((next.runs ?? []).map((item) => item.id)).toEqual([8, 7]);
  // By name, case aside, then by id: the server's `order by lower(g.name), g.id`.
  expect((next.session_groups ?? []).map((item) => item.id)).toEqual(["g3", "g0", "g1", "g2"]);
  // An item no delta named is the same object it was.
  expect((next.prs ?? [])[0]).toBe((body.prs ?? [])[0]);
  expect(next.waiting).toBe(body.waiting);
});

test("a remove drops the item", () => {
  const next = applyDelta(body, {
    ...noChange,
    items: {
      prs: { upsert: [], remove: ["acme/widgets#1"] },
      runs: { upsert: [], remove: ["7"] },
    },
  });
  expect((next.prs ?? []).map((item) => item.id)).toEqual(["acme/widgets#2"]);
  expect(next.runs).toEqual([]);
});

test("removing an id the page never held changes nothing", () => {
  const next = applyDelta(body, {
    ...noChange,
    items: { prs: { upsert: [], remove: ["acme/widgets#999"] } },
  });
  expect(next.prs).toEqual(body.prs);
  expect((next.prs ?? [])[0]).toBe((body.prs ?? [])[0]);
});

test("a list with no order is refused by name", () => {
  const unknownList = {
    ...noChange,
    items: { unknown_list: { upsert: [], remove: [] } },
  } as unknown as DeliveryLiveDelta;
  expect(() => applyDelta(body, unknownList)).toThrow("unknown_list");
});

test("every list of ORDERS has a key, and every key an order", () => {
  expect(Object.keys(KEYS).sort()).toEqual(Object.keys(ORDERS).sort());
});

test("a list with no key is refused by name", () => {
  // A list a newer server sends that this page has no key for.
  const unknownList = {
    ...noChange,
    items: { unknown_rows: { upsert: [{ session_id: "s-1" }], remove: [] } },
  } as unknown as DeliveryLiveDelta;
  expect(() => applyDelta(body, unknownList)).toThrow("unknown_rows has no client key");
});

/** A credential request of the reader's: a secret request asked at requestedAt, in state, or with
 *  no state, which a broker from before states sends and a reader takes as pending. It has no id. */
function request(
  recordId: string,
  requestedAt: string,
  state?: "pending" | "expired"
): CredentialPendingRow {
  return {
    dispatch_scopes: null,
    identifiers: ["GITHUB_TOKEN"],
    kind: "agent_secret",
    reason: "",
    record_id: recordId,
    requested_at: requestedAt,
    session: { enrollment: null, request: null },
    ...(state === undefined ? {} : { state }),
  };
}

function credentials(pending: CredentialPendingRow[] | null): CredentialRequestsLiveBody {
  return { pending, total: pending?.length ?? 0, broker: pending === null ? "none" : "answered" };
}

/** An open ask of the Inbox, with the fields its order reads; the rest of a row plays no part in a
 *  merge, so the row is cut to these. */
function ask(
  id: string,
  resolvedPriority: number | null,
  waitingOn: "human" | "agent",
  createdAt: string,
  lastReplyAt: string | null = null
): InboxRow {
  const row = {
    id,
    resolved_priority: resolvedPriority,
    waiting_on: waitingOn,
    created_at: createdAt,
    last_reply:
      lastReplyAt === null
        ? null
        : { author: { id: "alice@example.com", kind: "user" }, created_at: lastReplyAt },
  };
  return row as unknown as InboxRow;
}

function inbox(asks: InboxRow[]): InboxLiveBody {
  return { asks, total: asks.length };
}

/** The rows a list ends up in once rows are upserted into an empty one, in the order the page
 *  sorts them, by each row's key. */
function mergedPending(rows: CredentialPendingRow[]): string[] {
  const next = applyDelta(credentials([]), {
    ...noChange,
    items: { pending: { upsert: rows, remove: [] } },
  });
  return (next.pending ?? []).map((row) => row.record_id);
}

function mergedAsks(rows: InboxRow[]): string[] {
  const next = applyDelta(inbox([]), {
    ...noChange,
    items: { asks: { upsert: rows, remove: [] } },
  });
  return next.asks.map((row) => row.id);
}

test("a pending list merges by record_id", () => {
  // A credential request has no id: each row is held, replaced and removed by its record_id.
  const held = credentials([
    request("r-a", "2026-10-04T00:00:00Z", "pending"),
    request("r-b", "2026-10-03T23:00:00Z", "pending"),
    request("r-c", "2026-10-03T22:00:00Z", "pending"),
  ]);
  const next = applyDelta(held, {
    ...noChange,
    items: {
      pending: {
        upsert: [request("r-b", "2026-10-03T23:00:00Z", "expired")],
        remove: ["r-c"],
      },
    },
  });
  expect((next.pending ?? []).map((row) => [row.record_id, row.state])).toEqual([
    ["r-a", "pending"],
    ["r-b", "expired"],
  ]);
  expect((next.pending ?? [])[0]).toBe((held.pending ?? [])[0]);
});

test("a pending list the body holds as null takes the rows a delta upserts", () => {
  // A broker configured since the page's snapshot, which said none.
  const next = applyDelta(credentials(null), {
    ...noChange,
    items: { pending: { upsert: [request("r-a", "2026-10-04T00:00:00Z")], remove: [] } },
  });
  expect((next.pending ?? []).map((row) => row.record_id)).toEqual(["r-a"]);
});

/** A live session's state row, with the fields its order and its key read; the rest play no part
 *  in a merge. */
function stateRow(sessionId: string, title: string): AgentStateRow {
  return {
    capabilities: [],
    dir: `/work/${sessionId}`,
    host: "box",
    last_seen: null,
    machine_id: "box",
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

function agents(rows: AgentStateRow[]): AgentsLiveBody {
  return {
    agents: rows,
    complete: true,
    last_activity: {},
    last_seen: {},
    listener: "answered",
    open_asks: {},
    tmux_place: {},
    total: rows.length,
  };
}

test("an agents list merges by session_id, in session id order, and a seen entry by its key", () => {
  // A state row has no id: each row is held, replaced and removed by its session_id, and a row
  // that moved alone keeps every other row the very object it was.
  const held: AgentsLiveBody = {
    ...agents([stateRow("s-a", "planner"), stateRow("s-c", "reviewer"), stateRow("s-d", "tester")]),
    last_seen: { "s-a": 1, "s-c": 2 },
  };
  const next = applyDelta(held, {
    ...noChange,
    items: {
      agents: { upsert: [stateRow("s-c", "renamed"), stateRow("s-b", "builder")], remove: ["s-d"] },
    },
    maps: { last_seen: { "s-a": 3, "s-c": null } },
  });
  expect(next.agents.map((row) => [row.session_id, row.title])).toEqual([
    ["s-a", "planner"],
    ["s-b", "builder"],
    ["s-c", "renamed"],
  ]);
  expect(next.agents[0]).toBe(held.agents[0]);
  expect(next.last_seen).toEqual({ "s-a": 3 });
});
test("an asks list merges by id", () => {
  const held = inbox([
    ask("a-3", 0, "human", "2026-10-03T21:00:00Z"),
    ask("a-2", 1, "human", "2026-10-03T19:00:00Z"),
    ask("a-1", 2, "human", "2026-10-03T18:00:00Z"),
  ]);
  const next = applyDelta(held, {
    ...noChange,
    items: {
      asks: {
        upsert: [ask("a-1", 2, "human", "2026-10-03T18:00:00Z", "2026-10-04T00:10:00Z")],
        remove: ["a-3"],
      },
    },
  });
  expect(next.asks.map((row) => [row.id, row.last_reply?.created_at ?? null])).toEqual([
    ["a-2", null],
    ["a-1", "2026-10-04T00:10:00Z"],
  ]);
  expect(next.asks[0]).toBe(held.asks[1]);
});

// One row for each key of the pending order: the rows tie on every key before it, and every key
// after it would put them the other way round.
test("a pending or stateless request comes before an expired one", () => {
  expect(
    mergedPending([
      request("r-a", "2026-10-04T00:30:00Z", "expired"),
      request("r-c", "2026-10-04T00:00:00Z"),
      request("r-b", "2026-10-04T00:00:00Z", "pending"),
    ])
  ).toEqual(["r-b", "r-c", "r-a"]);
});

test("requests of one state come newest first, by the instant they were asked", () => {
  expect(
    mergedPending([
      request("r-a", "2026-10-04T00:00:00Z", "expired"),
      // A fraction the server writes with fewer digits sorts by its instant, not its text.
      request("r-b", "2026-10-04T00:00:00.5Z", "expired"),
    ])
  ).toEqual(["r-b", "r-a"]);
});

test("requests asked at one instant come by record_id, ascending", () => {
  expect(
    mergedPending([
      request("r-b", "2026-10-04T00:00:00Z", "pending"),
      request("r-a", "2026-10-04T00:00:00.000Z", "pending"),
    ])
  ).toEqual(["r-a", "r-b"]);
});

// One row for each key of the Inbox's order (listInbox's `order by`), as above.
test("asks come by resolved priority, ascending, with no priority last", () => {
  expect(
    mergedAsks([
      ask("a-9", null, "human", "2026-10-04T01:00:00Z"),
      ask("a-8", 2, "human", "2026-10-04T00:30:00Z"),
      ask("a-1", 0, "agent", "2026-10-03T00:00:00Z"),
    ])
  ).toEqual(["a-1", "a-8", "a-9"]);
});

test("asks of one priority come with a person's turn before an agent's", () => {
  expect(
    mergedAsks([
      ask("a-9", 1, "agent", "2026-10-04T01:00:00Z"),
      ask("a-1", 1, "human", "2026-10-03T00:00:00Z"),
    ])
  ).toEqual(["a-1", "a-9"]);
});

test("asks of one priority and turn come newest first, by their last reply or else their asking", () => {
  expect(
    mergedAsks([
      ask("a-9", 1, "human", "2026-10-04T00:00:00Z"),
      ask("a-1", 1, "human", "2026-10-03T00:00:00Z", "2026-10-04T00:00:00.5Z"),
    ])
  ).toEqual(["a-1", "a-9"]);
});

test("asks that tie on every other key come by id, descending", () => {
  expect(
    mergedAsks([
      ask("5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c", 1, "human", "2026-10-04T00:00:00Z"),
      ask(
        "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d",
        1,
        "human",
        "2026-10-03T00:00:00Z",
        "2026-10-04T00:00:00Z"
      ),
    ])
  ).toEqual(["7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d", "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c"]);
});

test("a map entry is set, and a null entry is deleted", () => {
  const next = applyDelta(body, {
    ...noChange,
    maps: {
      issue_titles: { "ACME-1": null, "ACME-2": "Second issue" },
      session_pr_counts: { "s-1": 3 },
      components: { "ACME/web": { title: "web", parent: "ACME/api" } },
    },
  });
  expect(next.issue_titles).toEqual({ "ACME-2": "Second issue" });
  expect(next.session_pr_counts).toEqual({ "s-1": 3 });
  expect(next.components).toEqual({
    "ACME/api": { title: "api", parent: null },
    "ACME/web": { title: "web", parent: "ACME/api" },
  });
  expect(next.session_titles).toBe(body.session_titles);
  expect(body.issue_titles).toEqual({ "ACME-1": "First issue" });
});

test("a count is set inside its facet, and a null count is deleted", () => {
  const next = applyDelta(body, {
    ...noChange,
    counts: {
      facet_counts: {
        repo: { "acme/widgets": 3 },
        author: { octocat: null, hubot: 1 },
        issue: { "ACME-2": 1 },
      },
    },
  });
  expect(next.facet_counts as unknown).toEqual({
    repo: { "acme/widgets": 3 },
    author: { hubot: 1 },
    issue: { "ACME-2": 1 },
  });
  expect(next.color_counts).toBe(body.color_counts);
  expect(body.facet_counts?.author).toEqual({ octocat: 2 });
});

test("a whole field is replaced, waiting included", () => {
  const waiting = [{ merged_at: "2026-09-30T21:00:00Z", deployed_at: "2026-10-01T04:00:00Z" }];
  const window = { from: "2026-10-01T00:05:00Z", to: "2026-10-03T00:05:00Z" };
  const next = applyDelta(body, { ...noChange, set: { waiting, window } });
  expect(next.waiting).toEqual(waiting);
  expect(next.window).toEqual(window);
  expect(next.prs).toBe(body.prs);
});

test("an empty delta returns the same object", () => {
  expect(applyDelta(body, noChange)).toBe(body);
});

test("revision changes apply section by section; null deletes the key", () => {
  const revs: DeliveryLiveRevs = {
    items: { prs: { "acme/widgets#1": "aaaaaaaaaaaaaaaa", "acme/widgets#2": "bbbbbbbbbbbbbbbb" } },
    maps: { issue_titles: { "ACME-1": "cccccccccccccccc" } },
    counts: { facet_counts: { author: { octocat: "dddddddddddddddd" } } },
    fields: { waiting: "eeeeeeeeeeeeeeee", window: "ffffffffffffffff" },
  };
  expect(
    applyRevs(revs, {
      items: { prs: { "acme/widgets#1": null, "acme/widgets#3": "1111111111111111" } },
      maps: { issue_titles: { "ACME-1": null, "ACME-2": "2222222222222222" } },
      counts: {
        facet_counts: { author: { octocat: null, hubot: "3333333333333333" } },
        color_counts: { repo: { "acme/widgets": "4444444444444444" } },
      },
      fields: { waiting: "5555555555555555" },
    })
  ).toEqual({
    items: { prs: { "acme/widgets#2": "bbbbbbbbbbbbbbbb", "acme/widgets#3": "1111111111111111" } },
    maps: { issue_titles: { "ACME-2": "2222222222222222" } },
    counts: {
      facet_counts: { author: { hubot: "3333333333333333" } },
      color_counts: { repo: { "acme/widgets": "4444444444444444" } },
    },
    fields: { waiting: "5555555555555555", window: "ffffffffffffffff" },
  });
  expect(applyRevs(revs, {})).toEqual(revs);
});

test("the server's delta applied to its snapshot is the snapshot a page subscribing afterwards gets", () => {
  // The frames Dispatch's own diff writes (packages/contracts/fixtures/live): a deploy, a merge
  // and two pull requests leaving the window. A delta never carries freshness, which has its own
  // frame, so it is the one field the two bodies may differ in.
  const held = snapshot as unknown as DeliveryLiveSnapshot;
  const next = after as unknown as DeliveryLiveSnapshot;
  const change = delta as unknown as DeliveryLiveDelta;
  const { freshness: _applied, ...applied } = applyDelta(
    held.body,
    change
  ) as DeliveryTimelineWithMeasures;
  const { freshness: _next, ...expected } = next.body as DeliveryTimelineWithMeasures;
  expect(applied).toEqual(expected);
  expect(applyRevs(held.revs, change.revs)).toEqual(next.revs);
});

test("the agents, pending and asks fixtures, with the delta applied, equal the after body", () => {
  // The list views' frames Dispatch's own diff writes: a session that started, one that ended and
  // a heartbeat's and an answered ask's seen entries; a credential request that expired, two
  // asked, one dismissed and the count moved; an ask with a new reply, one asked, one answered.
  for (const [snapshotFrame, deltaFrame, afterFrame] of [
    [agentsSnapshot, agentsDelta, agentsAfter],
    [credentialRequestsSnapshot, credentialRequestsDelta, credentialRequestsAfter],
    [inboxSnapshot, inboxDelta, inboxAfter],
  ]) {
    const held = snapshotFrame as unknown as DeliveryLiveSnapshot;
    const next = afterFrame as unknown as DeliveryLiveSnapshot;
    const change = deltaFrame as unknown as DeliveryLiveDelta;
    expect(applyDelta(held.body, change)).toEqual(next.body);
    expect(applyRevs(held.revs, change.revs)).toEqual(next.revs);
  }
});
