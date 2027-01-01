import { afterEach, expect, test } from "bun:test";

import type { Result } from "../../web/src/api/paths";
import type { IssueSummary } from "../../web/src/api/types";
import type { Endpoint } from "./endpoint";
import { changeIssueState, isIssueClosed, issueEndpoints, issueState } from "./endpoints/issues";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { askThread, person, project, type World, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(endpoints: readonly Endpoint[], given: World): Fake {
  const running = startFake({ endpoints, log: () => {}, world: given });
  started.push(running);
  return running;
}

function shell(): { running: Fake; world: World } {
  const scenario = shellScenario();
  return { running: fake(scenario.endpoints, scenario.world), world: scenario.world };
}

const PAGE_QUERY = "?artifacts=documents&versions=latest&referenced_by_count=none";

async function call(
  running: Fake,
  method: string,
  path: string,
  given: { body?: unknown; login?: string; rawBody?: string } = {}
): Promise<{ status: number; body: unknown }> {
  const headers: Record<string, string> = { origin: running.url };
  if (given.login !== undefined) headers.cookie = `dispatch_fake_login=${given.login}`;
  const body = given.rawBody ?? (given.body === undefined ? undefined : JSON.stringify(given.body));
  if (body !== undefined) headers["content-type"] = "application/json";
  const response = await fetch(`${running.url}${path}`, {
    body,
    headers,
    method,
  });
  const text = await response.text();
  return { body: text === "" ? undefined : JSON.parse(text), status: response.status };
}

function keysOf(value: unknown): string[] {
  return typeof value === "object" && value !== null ? Object.keys(value) : [];
}

async function report(running: Fake) {
  const { hidden, ...rest } = (await (await fetch(`${running.url}/__fake/report`)).json()) as {
    checked: number;
    hidden: string[];
    offContract: string[];
    unanswered: string[];
  };
  expect(hidden).toEqual([]);
  return rest;
}

async function readIssue(running: Fake, key: string, login?: string) {
  const read = await call(running, "GET", `/api/v1/issues/${key}${PAGE_QUERY}`, { login });
  expect(read.status).toBe(200);
  return read.body as Result<"/api/v1/issues/{key}", "get">;
}

function mark(running: Fake, key: string, body: unknown) {
  return call(running, "PUT", `/api/v1/me/issues/${key}/state`, { body });
}

function patchIssue(running: Fake, key: string, body: unknown) {
  return call(running, "PATCH", `/api/v1/issues/${key}`, { body });
}

test("GET /api/v1/me/state answers {} before the person marks any issue, on the contract", async () => {
  const { running } = shell();

  const state = await call(running, "GET", "/api/v1/me/state");

  expect(state).toEqual({ body: {}, status: 200 });
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });
});

test("a mark PUT on an issue is read back by GET /api/v1/me/state, and each member left out keeps its value", async () => {
  const { running } = shell();

  const other = await mark(running, "CORE-9", { dismissed: ["row-1"] });
  const first = await mark(running, "CORE-12", { last_read_seq: 3 });
  const second = await mark(running, "CORE-12", { pinned: true, seq: 4 });
  const third = await mark(running, "CORE-12", { dismissed: ["row-2"], pinned: null });
  const state = await call(running, "GET", "/api/v1/me/state");
  const cleared = await mark(running, "CORE-9", { dismissed: [], last_read_seq: 0, pinned: false });

  const core12 = { dismissed: ["row-2"], last_read_seq: 3, pinned: true, seq: 4 };
  const core9 = { dismissed: ["row-1"], last_read_seq: 0, pinned: false, seq: 0 };
  expect(first).toEqual({
    body: { dismissed: [], last_read_seq: 3, pinned: false, seq: 0 },
    status: 200,
  });
  expect(second).toEqual({
    body: { dismissed: [], last_read_seq: 3, pinned: true, seq: 4 },
    status: 200,
  });
  expect(third).toEqual({ body: core12, status: 200 });
  expect(other).toEqual({ body: core9, status: 200 });
  expect(state).toEqual({ body: { "CORE-9": core9, "CORE-12": core12 }, status: 200 });
  expect(keysOf(state.body)).toEqual(["CORE-12", "CORE-9"]);
  expect(cleared).toEqual({
    body: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    status: 200,
  });
  expect(await report(running)).toEqual({ checked: 6, offContract: [], unanswered: [] });
});

test("a mark PUT is refused as Dispatch refuses it: a last_read_seq out of range, and a stale seq with the mark held", async () => {
  const { running } = shell();
  await mark(running, "CORE-12", { seq: 5 });

  const negative = await mark(running, "CORE-12", { last_read_seq: -1 });
  const past = await mark(running, "CORE-12", { last_read_seq: 2_147_483_648 });
  const stale = await mark(running, "CORE-12", { pinned: true, seq: 5 });
  const lower = await mark(running, "CORE-12", { pinned: true, seq: 4 });
  const unknown = await mark(running, "CORE-404", { pinned: true });
  const member = await mark(running, "CORE-12", { colour: "red", pinned: true });
  const state = await call(running, "GET", "/api/v1/me/state");

  const range = "last_read_seq must be from 0 to 2147483647";
  expect(negative).toEqual({ body: { code: "INVALID_STATE", error: range }, status: 400 });
  expect(past).toEqual({ body: { code: "INVALID_STATE", error: range }, status: 400 });
  const held = { dismissed: [], last_read_seq: 0, pinned: false, seq: 5 };
  expect(stale).toEqual({
    body: { code: "STATE_STALE", error: "user state was updated by another write", state: held },
    status: 409,
  });
  expect(lower).toEqual(stale);
  expect(unknown.status).toBe(501);
  expect(member.status).toBe(501);
  expect(state).toEqual({ body: { "CORE-12": held }, status: 200 });
  expect(await report(running)).toEqual({
    checked: 6,
    offContract: [],
    unanswered: [
      "PUT /api/v1/me/issues/CORE-404/state: issue absent from the fixture",
      "PUT /api/v1/me/issues/CORE-12/state: unmodelled mark field: colour",
    ],
  });
});

test("another world reads neither the marks nor the status one world wrote", async () => {
  const { running } = shell();

  await mark(running, "CORE-12", { pinned: true });
  await patchIssue(running, "CORE-12", { status: "done" });

  expect(await call(running, "GET", "/api/v1/me/state", { login: "bob" })).toEqual({
    body: {},
    status: 200,
  });
  expect((await readIssue(running, "CORE-12", "bob")).status).toBe("triage");
  expect(keysOf((await call(running, "GET", "/api/v1/me/state")).body)).toEqual(["CORE-12"]);
  expect((await readIssue(running, "CORE-12")).status).toBe("done");
  expect((await report(running)).offContract).toEqual([]);
});

test("the issue read answers the page's query from the world's state, and Close issue and Reopen write it", async () => {
  const { running } = shell();

  const before = await readIssue(running, "CORE-12");
  const closed = await patchIssue(running, "CORE-12", { status: "done" });
  const afterClose = await readIssue(running, "CORE-12");
  const reopened = await patchIssue(running, "CORE-12", { status: "backlog" });
  const afterReopen = await readIssue(running, "CORE-12");
  const other = await readIssue(running, "CORE-9");

  expect(before).toMatchObject({
    artifacts: [{ id: "019a2c01-0000-7000-8000-00000000d012", primary: true, slug: "spec" }],
    closed_at: null,
    key: "CORE-12",
    last_seq: 0,
    status: "triage",
  });
  expect(closed.status).toBe(200);
  expect(closed.body).toMatchObject({ key: "CORE-12", last_seq: 1, status: "done" });
  expect(afterClose).toMatchObject({ last_seq: 1, status: "done" });
  expect(closed.body).toMatchObject({ closed_at: afterClose.closed_at });
  expect(Number.isNaN(Date.parse(afterClose.closed_at ?? ""))).toBe(false);
  expect(reopened.status).toBe(200);
  expect(reopened.body).toMatchObject({ closed_at: null, last_seq: 2, status: "backlog" });
  expect(afterReopen).toMatchObject({ closed_at: null, last_seq: 2, status: "backlog" });
  expect(other).toMatchObject({ closed_at: null, key: "CORE-9", last_seq: 0, status: "triage" });
  expect(await report(running)).toEqual({ checked: 6, offContract: [], unanswered: [] });
});

test("the status write is refused as Dispatch refuses a blank status and one outside the lifecycle, and leaves other fields unmodelled", async () => {
  const { running } = shell();

  const blank = await patchIssue(running, "CORE-12", { status: " " });
  const unknown = await patchIssue(running, "CORE-12", { status: "closed" });
  const title = await patchIssue(running, "CORE-12", { title: "Renamed" });
  const empty = await patchIssue(running, "CORE-12", {});
  const bare = await call(running, "GET", "/api/v1/issues/CORE-12");

  expect(blank).toEqual({
    body: { code: "INVALID_ISSUE", error: "status must not be blank" },
    status: 400,
  });
  expect(unknown).toEqual({
    body: { code: "INVALID_STATUS", error: "status is not in the Legion lifecycle" },
    status: 400,
  });
  expect(title.status).toBe(501);
  expect(empty.status).toBe(501);
  expect(bare.status).toBe(501);
  expect((await readIssue(running, "CORE-12")).status).toBe("triage");
  expect(await report(running)).toEqual({
    checked: 3,
    offContract: [],
    unanswered: [
      "PATCH /api/v1/issues/CORE-12: unmodelled issue field: title",
      "PATCH /api/v1/issues/CORE-12: expected status as a string",
      "GET /api/v1/issues/CORE-12: expected artifacts=documents, versions=latest and referenced_by_count=none",
    ],
  });
});

test("an endpoint of another group reads and writes an issue's status through issueState and changeIssueState", async () => {
  const { running, world: held } = shell();

  expect(issueState(held, "CORE-12")).toMatchObject({
    conversationNodes: false,
    lastSeq: 0,
    status: "triage",
  });
  expect(issueState(held, "CORE-404")).toBeUndefined();
  expect(isIssueClosed(held, "CORE-12")).toBe(false);
  const written = changeIssueState(held, "CORE-12", { status: "done" });
  expect(isIssueClosed(held, "CORE-12")).toBe(true);
  const event = changeIssueState(held, "CORE-12", { conversationNodes: true });

  expect(written).toMatchObject({ lastSeq: 1, status: "done" });
  expect(event).toMatchObject({
    closedAt: written.closedAt,
    conversationNodes: true,
    lastSeq: 2,
    status: "done",
  });
  expect(await readIssue(running, "CORE-12")).toMatchObject({
    closed_at: written.closedAt,
    conversation_nodes: true,
    last_seq: 2,
    status: "done",
  });
  expect(() => changeIssueState(held, "CORE-404", {})).toThrow("issue absent from the fixture");
  expect(() => isIssueClosed(held, "CORE-404")).toThrow("issue absent from the fixture");
});

test("a scenario gives an issue a spec document or leaves it out, and the issue read carries it", async () => {
  const given = world({
    issues: [
      {
        key: "CORE-1",
        project: "CORE",
        spec: {
          id: "019a2c01-0000-7000-8000-00000000d001",
          text: "# Plan\n\n- [x] one\n  - [ ] two\n",
        },
        conversationNodes: true,
        title: "With a spec",
      },
      { key: "CORE-2", project: "CORE", status: "done", title: "Closed, no spec" },
    ],
    projects: [project({ key: "CORE" })],
    signedInAs: person("alice"),
  });
  const running = fake(issueEndpoints, given);

  const withSpec = await readIssue(running, "CORE-1");
  const without = await readIssue(running, "CORE-2");

  expect(withSpec).toMatchObject({
    approval_gate: [
      { approval: { state: "draft" }, artifact_id: "019a2c01-0000-7000-8000-00000000d001" },
    ],
    artifact_count: 1,
    artifacts: [{ id: "019a2c01-0000-7000-8000-00000000d001", primary: true, slug: "spec" }],
    conversation_nodes: true,
    primary_artifact_id: "019a2c01-0000-7000-8000-00000000d001",
    progress: { tasks: { done: 1, total: 2 } },
    status: "triage",
  });
  expect(without).toMatchObject({
    approval_gate: [{ approval: null, artifact_id: null }],
    artifact_count: 0,
    artifacts: [],
    closed_at: given.at,
    conversation_nodes: false,
    primary_artifact_id: "",
    progress: { tasks: null },
    status: "done",
  });
  expect(await report(running)).toEqual({ checked: 2, offContract: [], unanswered: [] });
});

test("issue reads refuse invalid and repeated options in Go's order before looking up the key", async () => {
  const { running } = shell();
  const path = "/api/v1/issues/CORE%2D404";
  for (const [query, error] of [
    [
      "?artifacts=bad&versions=bad&referenced_by_count=none&referenced_by_count=none",
      "referenced_by_count must be given once, as none",
    ],
    ["?artifacts=documents&artifacts=documents", "artifacts must be given once, as documents"],
    [`${PAGE_QUERY}&versions=all`, "versions must be given once, as latest"],
    ["?versions=LATEST", "versions must be given once, as latest"],
  ]) {
    expect(await call(running, "GET", `${path}${query}`)).toEqual({
      body: { code: "INVALID_QUERY", error },
      status: 400,
    });
  }
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });
});

test("issue PATCH validates status before looking up an issue", async () => {
  const { running } = shell();
  const path = "/api/v1/issues/CORE%2D404";
  expect(await call(running, "PATCH", path, { body: { status: " " } })).toEqual({
    body: { code: "INVALID_ISSUE", error: "status must not be blank" },
    status: 400,
  });
  expect(await call(running, "PATCH", path, { body: { status: "invalid" } })).toEqual({
    body: { code: "INVALID_STATUS", error: "status is not in the Legion lifecycle" },
    status: 400,
  });
  expect((await call(running, "PATCH", path, { body: { status: "done" } })).status).toBe(501);
});

test("issue PATCH trims Go whitespace around a status", async () => {
  const { running } = shell();
  const path = "/api/v1/issues/CORE-12";
  expect(await call(running, "PATCH", path, { body: { status: "\uFEFFdone" } })).toEqual({
    body: { code: "INVALID_STATUS", error: "status is not in the Legion lifecycle" },
    status: 400,
  });
  const written = await call(running, "PATCH", path, { body: { status: "\u0085done\u00A0" } });
  expect(written.status).toBe(200);
  expect(written.body).toMatchObject({ last_seq: 1, status: "done" });
});

test("a repeat of Close issue returns a conflict and leaves the closed issue intact", async () => {
  const { running } = shell();
  const path = "/api/v1/issues/CORE-12";
  expect((await call(running, "PATCH", path, { body: { status: "done" } })).status).toBe(200);
  const closed = await readIssue(running, "CORE-12");
  expect(await call(running, "PATCH", path, { body: { status: "done" } })).toEqual({
    body: { code: "ISSUE_CLOSED", error: "issue is closed" },
    status: 409,
  });
  expect(await readIssue(running, "CORE-12")).toEqual(closed);

  expect((await call(running, "PATCH", path, { body: { status: "backlog" } })).status).toBe(200);
  expect((await call(running, "PATCH", path, { body: { status: "done" } })).status).toBe(200);
  expect(await readIssue(running, "CORE-12")).toMatchObject({ last_seq: 3, status: "done" });
  expect(await report(running)).toEqual({ checked: 7, offContract: [], unanswered: [] });
});

test("encoded issue paths share state with literal paths only within their login", async () => {
  const { running } = shell();
  const marked = await call(running, "PUT", "/api/v1/me/issues/%43ORE%2D12/state", {
    body: { pinned: true, seq: 1 },
  });
  expect(marked.status).toBe(200);
  expect(
    (await call(running, "PATCH", "/api/v1/issues/%43ORE%2D12", { body: { status: "done" } }))
      .status
  ).toBe(200);
  expect(await readIssue(running, "CORE-12")).toMatchObject({ key: "CORE-12", status: "done" });
  expect(await call(running, "GET", "/api/v1/me/state")).toEqual({
    body: { "CORE-12": marked.body },
    status: 200,
  });

  const bob = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { pinned: false, seq: 1 },
    login: "bob",
  });
  expect(bob.status).toBe(200);
  expect(await readIssue(running, "%43ORE%2D12", "bob")).toMatchObject({ status: "triage" });
  expect((await call(running, "GET", "/api/v1/me/state", { login: "bob" })).body).toEqual({
    "CORE-12": bob.body,
  });
  expect((await call(running, "GET", "/api/v1/me/state")).body).toEqual({ "CORE-12": marked.body });
  for (const key of ["%2543ORE-12", "CORE%2F12", "CORE-%", "CORE-12%00"]) {
    expect((await call(running, "GET", `/api/v1/issues/${key}${PAGE_QUERY}`)).status).toBe(501);
  }
  expect((await report(running)).offContract).toEqual([]);
});

test("a later issue write keeps updated_at when the clock moves backwards", async () => {
  const { running, world: held } = shell();
  const later = new Date(Date.parse(held.at) + 2_000).toISOString();
  const earlier = new Date(Date.parse(held.at) + 1_000).toISOString();
  changeIssueState(held, "CORE-12", { status: "done" }, later);
  changeIssueState(held, "CORE-12", { status: "backlog" }, earlier);
  expect(await readIssue(running, "CORE-12")).toMatchObject({
    last_seq: 2,
    status: "backlog",
    updated_at: later,
  });
});

test("issue task progress counts Markdown list items and ignores task-looking code", async () => {
  const given = world({
    issues: [
      {
        key: "CORE-1",
        project: "CORE",
        spec: {
          id: "019a2c01-0000-7000-8000-00000000d001",
          text: "```markdown\n- [x] sample only\n```\n\n1. [x] real task\n2. [ ] pending task\n",
        },
        title: "Task progress",
      },
    ],
  });
  const running = fake(issueEndpoints, given);
  expect((await readIssue(running, "CORE-1")).progress).toEqual({
    children: null,
    tasks: { done: 1, total: 2 },
  });
});

test("the pinned list follows the marks: Pin adds an issue, Unpin takes it off, a seed stays until unpinned", async () => {
  const { running, world: held } = shell();
  const pinnedList = async (target: Fake) =>
    (await call(target, "GET", "/api/v1/issues?pinned=true")).body as IssueSummary[];

  expect(await pinnedList(running)).toEqual([]);
  await mark(running, "CORE-12", { pinned: true });
  await patchIssue(running, "CORE-12", { status: "done" });
  const pinned = await pinnedList(running);
  await mark(running, "CORE-12", { pinned: false });

  expect(
    pinned.map(({ key, open_asks, status, title }) => ({ key, open_asks, status, title }))
  ).toEqual([{ key: "CORE-12", open_asks: 0, status: "done", title: "Lease handover" }]);
  expect(Number.isNaN(Date.parse(pinned[0]?.closed_at ?? ""))).toBe(false);
  expect(await pinnedList(running)).toEqual([]);
  const seeded = fake(shellScenario().endpoints, { ...held, pinnedIssues: pinned });
  expect((await pinnedList(seeded)).map(({ key }) => key)).toEqual(["CORE-12"]);
  await mark(seeded, "CORE-12", { pinned: false });
  expect(await pinnedList(seeded)).toEqual([]);
  expect((await report(running)).offContract).toEqual([]);
  expect((await report(seeded)).offContract).toEqual([]);
});

test("the subscriber read answers an issue the scenario lists only among its issues", async () => {
  const given = world({ issues: [{ key: "CORE-1", project: "CORE", title: "Alone" }] });
  const running = fake(issueEndpoints, given);

  expect(await call(running, "GET", "/api/v1/issues/CORE-1/subscribers")).toEqual({
    body: [],
    status: 200,
  });
  expect((await call(running, "GET", "/api/v1/issues/CORE-2/subscribers")).status).toBe(501);
});

test("GET /api/v1/issues/{key}/asks lists an issue's questions, and state=open its open ones, on the contract", async () => {
  const author = { id: "01a2c0de-0000-7000-8000-000000000001", kind: "session" } as const;
  const asked = { key: "CORE-21", project: "CORE", title: "Two questions" };
  const question = (id: string, answer: { by: string; selected: string[] } | null) =>
    askThread({
      answer,
      at: "2026-01-01T00:00:01.000Z",
      author,
      id,
      issue: asked,
      options: ["Yes", "No"],
      question: `Question ${id}?`,
      readThrough: 0,
      replies: [],
    });
  const running = fake(
    issueEndpoints,
    world({
      issues: [{ key: "CORE-20", project: "CORE", title: "No questions" }, asked],
      projects: [project({ key: "CORE" })],
      signedInAs: person("alice"),
      threads: [
        question("q-open", null),
        question("q-answered", { by: "alice", selected: ["Yes"] }),
      ],
    })
  );
  const ids = async (path: string) => {
    const read = await call(running, "GET", path);
    expect(read.status).toBe(200);
    return (read.body as { id: string; state: string }[]).map((row) => `${row.id} ${row.state}`);
  };

  expect(await ids("/api/v1/issues/CORE-20/asks")).toEqual([]);
  expect(await ids("/api/v1/issues/CORE-20/asks?state=open")).toEqual([]);
  expect(await ids("/api/v1/issues/CORE-21/asks")).toEqual(["q-open open", "q-answered answered"]);
  expect(await ids("/api/v1/issues/CORE-21/asks?state=open")).toEqual(["q-open open"]);
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });
});

test("the Threads tab's reads answer an issue with no events, messages or handoffs, and refuse as Dispatch refuses", async () => {
  const { running } = shell();
  const ask = "019a2c01-0000-7000-8000-000000000101";
  const get = (path: string) => call(running, "GET", path);
  const invalid = (error: string) => ({ body: { code: "INVALID_QUERY", error }, status: 400 });

  for (const query of [
    "?after=0&limit=1",
    "?limit=1&order=desc",
    "?limit=200&order=desc",
    "?before=3&limit=200",
  ]) {
    expect(await get(`/api/v1/issues/CORE-12/events${query}`)).toEqual({ body: [], status: 200 });
  }
  expect(await get("/api/v1/issues/CORE-12/events?before=")).toEqual(
    invalid("before must be an integer from 0 to 2147483647")
  );
  expect(await get("/api/v1/issues/CORE-12/events?after=2147483648")).toEqual(
    invalid("after must be an integer from 0 to 2147483647")
  );
  expect(await get("/api/v1/issues/CORE-12/events?order=newest")).toEqual(
    invalid("order must be asc or desc")
  );
  for (const limit of ["0", "201", "ten"]) {
    expect(await get(`/api/v1/issues/CORE-12/events?limit=${limit}`)).toEqual(
      invalid("limit must be between 1 and 200")
    );
  }
  expect(await get("/api/v1/issues/CORE-12/events?after=1&order=desc")).toEqual(
    invalid("after cannot be combined with before or order=desc")
  );
  expect(await get("/api/v1/issues/CORE-12/messages?person=in&limit=20&order=activity")).toEqual({
    body: { before: null, remaining: 0, threads: [] },
    status: 200,
  });
  expect(await get("/api/v1/issues/CORE-12/messages")).toEqual({ body: [], status: 200 });
  expect(await get(`/api/v1/issues/CORE-12/messages/${ask}`)).toEqual({
    body: { code: "NOT_FOUND", error: "not found" },
    status: 404,
  });
  expect(await get(`/api/v1/handoffs/${ask}`)).toEqual({
    body: { code: "HANDOFF_NOT_FOUND", error: `handoff ${ask} not found` },
    status: 404,
  });
  expect(await get("/api/v1/handoffs/not-a-uuid")).toEqual({
    body: { code: "HANDOFF_ID_INPUT", error: "handoff id must be a full uuid" },
    status: 400,
  });
  for (const path of [
    "/api/v1/issues/CORE-12/events?ids=1",
    "/api/v1/issues/CORE-12/messages?limit=20",
    "/api/v1/issues/CORE-12/messages/019a2c01",
    "/api/v1/issues/CORE-404/events?limit=1&order=desc",
    "/api/v1/issues/CORE-404/messages",
  ]) {
    expect((await get(path)).status).toBe(501);
  }
  const seen = await report(running);
  expect(seen.offContract).toEqual([]);
  expect(seen.checked).toBe(16);
  expect(seen.unanswered).toHaveLength(5);
});

const SHELL_SPECS = [
  ["CORE-12", "019a2c01-0000-7000-8000-00000000d012"],
  ["INFRA-7", "019a2c01-0000-7000-8000-00000000e007"],
  ["CORE-9", "019a2c01-0000-7000-8000-00000000d009"],
] as const;

test("the Dashboard and Spec tab reads answer each issue of the shell that has a spec, from the world, on the contract", async () => {
  const { running, world: given } = shell();

  for (const [key, spec] of SHELL_SPECS) {
    const text = given.issues.find((issue) => issue.key === key)?.spec?.text ?? "";
    expect(await call(running, "GET", `/api/v1/artifacts/${spec}/text`)).toEqual({
      body: { asks: [], markdown: text, token: `${spec}:1`, unsettled: false, version: 1 },
      status: 200,
    });
    const blocks = await call(running, "GET", `/api/v2/artifacts/${spec}?include=blocks`);
    expect(blocks).toMatchObject({
      body: {
        blocks: [],
        id: spec,
        issue_key: key,
        latest_version: 1,
        latest_version_size: Buffer.byteLength(text),
        primary: true,
        ref_key: `${key}/spec`,
        slug: "spec",
        version_count: 1,
      },
      status: 200,
    });
    const project = key.split("-")[0];
    expect(await call(running, "GET", `/api/v1/projects/${project}/architecture-sources`)).toEqual({
      body: [],
      status: 200,
    });
    expect(await call(running, "GET", `/api/v1/issues/${key}/handoffs`)).toEqual({
      body: [],
      status: 200,
    });
    expect(
      await call(running, "GET", `/api/v1/issues/${key}/results?results=standing&comparisons=none`)
    ).toEqual({ body: { checks: [], issue: key, verification_artifact_id: "" }, status: 200 });
    expect(await call(running, "GET", `/api/v1/issues/${key}/coverage`)).toEqual({
      body: {
        gaps: ["the spec marks no requirements"],
        has_plan: false,
        issue: key,
        requirements: [],
        spec_artifact_id: spec,
      },
      status: 200,
    });
    expect(await call(running, "GET", `/api/v1/issues/${key}/decisions?view=spec-marks`)).toEqual({
      body: { decisions: [], document: null, entries: [], open_questions: [] },
      status: 200,
    });
    expect(await call(running, "GET", `/api/v1/me/documents/${spec}/read`)).toEqual({
      body: { artifact_id: spec, read_at: null, version: null },
      status: 200,
    });
  }
  expect(await report(running)).toEqual({ checked: 24, offContract: [], unanswered: [] });
});

test("the Dashboard and Spec tab reads leave unanswered what the world does not hold", async () => {
  const spec = "019a2c01-0000-7000-8000-00000000d001";
  const running = fake(
    issueEndpoints,
    world({
      issues: [
        { key: "CORE-1", project: "CORE", spec: { id: spec, text: "# One\n" }, title: "Spec" },
        { key: "CORE-2", project: "CORE", title: "No spec" },
        {
          key: "CORE-3",
          project: "CORE",
          spec: {
            id: "019a2c01-0000-7000-8000-00000000d003",
            text: ":::requirement{#r1}\nA.\n:::\n",
          },
          title: "Requirements",
        },
      ],
      projects: [project({ key: "CORE" })],
    })
  );
  const unknown = "019a2c01-0000-7000-8000-00000000dfff";

  for (const path of [
    `/api/v1/artifacts/${unknown}/text`,
    `/api/v2/artifacts/${unknown}?include=blocks`,
    `/api/v2/artifacts/${spec}?include=text`,
    `/api/v1/me/documents/${unknown}/read`,
    "/api/v1/issues/CORE-9/handoffs",
    "/api/v1/issues/CORE-9/results?results=standing&comparisons=none",
    "/api/v1/issues/CORE-1/results",
    "/api/v1/projects/INFRA/architecture-sources",
    "/api/v1/issues/CORE-2/coverage",
    "/api/v1/issues/CORE-3/coverage",
    "/api/v1/issues/CORE-1/decisions",
    "/api/v1/issues/CORE-9/decisions?view=spec-marks",
  ]) {
    expect({ path, status: (await call(running, "GET", path)).status }).toEqual({
      path,
      status: 501,
    });
  }
  expect(
    (await call(running, "PUT", `/api/v1/me/documents/${unknown}/read`, { body: { version: 1 } }))
      .status
  ).toBe(501);
  expect(await call(running, "GET", "/api/v1/issues/CORE-2/decisions?view=spec-marks")).toEqual({
    body: { decisions: [], document: null, entries: [], open_questions: [] },
    status: 200,
  });
  const seen = await report(running);
  expect(seen.offContract).toEqual([]);
  expect(seen.unanswered.length).toBe(13);
});

test("the Spec tab's reads refuse as Dispatch refuses a version and a view", async () => {
  const { running } = shell();
  const [key, spec] = SHELL_SPECS[0];
  const version = "version must be a whole number from 0 to 2147483647";

  for (const body of [{}, { version: null }, { version: -1 }, { version: 2_147_483_648 }]) {
    expect(await call(running, "PUT", `/api/v1/me/documents/${spec}/read`, { body })).toEqual({
      body: { code: "INVALID_STATE", error: version },
      status: 400,
    });
  }
  for (const view of ["view=all", "view=spec-marks&view=spec-marks"]) {
    expect(await call(running, "GET", `/api/v1/issues/${key}/decisions?${view}`)).toEqual({
      body: { code: "INVALID_QUERY", error: "view must be given once, as spec-marks" },
      status: 400,
    });
  }
  expect(await call(running, "GET", `/api/v1/me/documents/${spec}/read`)).toMatchObject({
    body: { version: null },
  });
  expect(await report(running)).toEqual({ checked: 7, offContract: [], unanswered: [] });
});

test("a read-mark PUT is read back for its document and its person alone", async () => {
  const { running } = shell();
  const [[, spec], [, other]] = SHELL_SPECS;

  const put = await call(running, "PUT", `/api/v1/me/documents/${spec}/read`, {
    body: { version: 1 },
  });

  expect(put).toMatchObject({ body: { artifact_id: spec, version: 1 }, status: 200 });
  expect(typeof (put.body as { read_at: unknown }).read_at).toBe("string");
  expect(await call(running, "GET", `/api/v1/me/documents/${spec}/read`)).toEqual(put);
  expect(await call(running, "GET", `/api/v1/me/documents/${other}/read`)).toEqual({
    body: { artifact_id: other, read_at: null, version: null },
    status: 200,
  });
  expect(await call(running, "GET", `/api/v1/me/documents/${spec}/read`, { login: "bob" })).toEqual(
    { body: { artifact_id: spec, read_at: null, version: null }, status: 200 }
  );
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });
});
