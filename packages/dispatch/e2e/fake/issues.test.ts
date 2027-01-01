import { afterEach, expect, test } from "bun:test";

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
  given: { body?: unknown; login?: string } = {}
): Promise<{ status: number; body: unknown }> {
  const headers: Record<string, string> = { origin: running.url };
  if (given.login !== undefined) headers.cookie = `dispatch_fake_login=${given.login}`;
  if (given.body !== undefined) headers["content-type"] = "application/json";
  const response = await fetch(`${running.url}${path}`, {
    body: given.body === undefined ? undefined : JSON.stringify(given.body),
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
  return (await (await fetch(`${running.url}/__fake/report`)).json()) as {
    checked: number;
    offContract: string[];
    unanswered: string[];
  };
}

async function readIssue(running: Fake, key: string, login?: string) {
  const read = await call(running, "GET", `/api/v1/issues/${key}${PAGE_QUERY}`, { login });
  expect(read.status).toBe(200);
  return read.body as {
    artifacts: { id: string; primary: boolean; slug: string }[];
    artifact_count: number;
    closed_at: string | null;
    conversation_nodes: boolean;
    key: string;
    last_seq: number;
    primary_artifact_id: string;
    progress: { tasks: { done: number; total: number } | null };
    status: string;
  };
}

test("GET /api/v1/me/state answers {} before the person marks any issue, on the contract", async () => {
  const { running } = shell();

  const state = await call(running, "GET", "/api/v1/me/state");

  expect(state).toEqual({ body: {}, status: 200 });
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });
});

test("a mark PUT on an issue is read back by GET /api/v1/me/state, and each member left out keeps its value", async () => {
  const { running } = shell();

  const first = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { last_read_seq: 3 },
  });
  const second = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { pinned: true, seq: 4 },
  });
  const third = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { dismissed: ["row-2"], pinned: null },
  });
  const other = await call(running, "PUT", "/api/v1/me/issues/CORE-9/state", {
    body: { dismissed: ["row-1"] },
  });
  const state = await call(running, "GET", "/api/v1/me/state");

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
  expect(await report(running)).toEqual({ checked: 5, offContract: [], unanswered: [] });
});

test("a mark PUT is refused as Dispatch refuses it: a last_read_seq out of range, and a stale seq with the mark held", async () => {
  const { running } = shell();
  await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", { body: { seq: 5 } });

  const negative = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { last_read_seq: -1 },
  });
  const past = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { last_read_seq: 2_147_483_648 },
  });
  const stale = await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", {
    body: { pinned: true, seq: 5 },
  });
  const unknown = await call(running, "PUT", "/api/v1/me/issues/CORE-404/state", {
    body: { pinned: true },
  });
  const state = await call(running, "GET", "/api/v1/me/state");

  const range = "last_read_seq must be from 0 to 2147483647";
  expect(negative).toEqual({ body: { code: "INVALID_STATE", error: range }, status: 400 });
  expect(past).toEqual({ body: { code: "INVALID_STATE", error: range }, status: 400 });
  const held = { dismissed: [], last_read_seq: 0, pinned: false, seq: 5 };
  expect(stale).toEqual({
    body: { code: "STATE_STALE", error: "user state was updated by another write", state: held },
    status: 409,
  });
  expect(unknown.status).toBe(501);
  expect(state).toEqual({ body: { "CORE-12": held }, status: 200 });
  expect(await report(running)).toEqual({
    checked: 5,
    offContract: [],
    unanswered: ["PUT /api/v1/me/issues/CORE-404/state: issue absent from the fixture"],
  });
});

test("another world reads neither the marks nor the status one world wrote", async () => {
  const { running } = shell();

  await call(running, "PUT", "/api/v1/me/issues/CORE-12/state", { body: { pinned: true } });
  await call(running, "PATCH", "/api/v1/issues/CORE-12", { body: { status: "done" } });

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
  const closed = await call(running, "PATCH", "/api/v1/issues/CORE-12", {
    body: { status: "done" },
  });
  const afterClose = await readIssue(running, "CORE-12");
  const reopened = await call(running, "PATCH", "/api/v1/issues/CORE-12", {
    body: { status: "backlog" },
  });
  const afterReopen = await readIssue(running, "CORE-12");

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
  expect(reopened.body).toMatchObject({ closed_at: null, last_seq: 2, status: "backlog" });
  expect(afterReopen).toMatchObject({ closed_at: null, last_seq: 2, status: "backlog" });
  expect(await report(running)).toEqual({ checked: 5, offContract: [], unanswered: [] });
});

test("the status write is refused as Dispatch refuses a blank status and one outside the lifecycle, and leaves other fields unmodelled", async () => {
  const { running } = shell();

  const blank = await call(running, "PATCH", "/api/v1/issues/CORE-12", { body: { status: " " } });
  const unknown = await call(running, "PATCH", "/api/v1/issues/CORE-12", {
    body: { status: "closed" },
  });
  const title = await call(running, "PATCH", "/api/v1/issues/CORE-12", {
    body: { title: "Renamed" },
  });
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
  expect(bare.status).toBe(501);
  expect((await readIssue(running, "CORE-12")).status).toBe("triage");
  expect(await report(running)).toEqual({
    checked: 3,
    offContract: [],
    unanswered: [
      "PATCH /api/v1/issues/CORE-12: unmodelled issue field: title",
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
    artifact_count: 1,
    artifacts: [{ id: "019a2c01-0000-7000-8000-00000000d001", primary: true, slug: "spec" }],
    conversation_nodes: true,
    primary_artifact_id: "019a2c01-0000-7000-8000-00000000d001",
    progress: { tasks: { done: 1, total: 2 } },
    status: "triage",
  });
  expect(without).toMatchObject({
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
