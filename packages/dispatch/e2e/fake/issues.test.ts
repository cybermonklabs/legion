import { afterEach, expect, test } from "bun:test";
import type { IssueAskRow, IssueSummary } from "@legion/contracts";
import type { Result } from "../../web/src/api/paths";
import type { Endpoint } from "./endpoint";
import { issueEndpoints } from "./endpoints/issues";
import { changeIssueState, isIssueClosed, issueState } from "./issue-state";
import { CONVERSATION_IDS, CONVERSATION_KEY, conversationScenario } from "./scenarios/conversation";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";
import { askThread, type Issue, person, project, type World, world } from "./world";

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
  given: {
    body?: unknown;
    headers?: Record<string, string>;
    key?: string;
    login?: string;
    rawBody?: string;
  } = {}
): Promise<{ status: number; body: unknown }> {
  const headers: Record<string, string> = { ...given.headers, origin: running.url };
  if (given.login !== undefined) headers.cookie = `dispatch_fake_login=${given.login}`;
  if (given.key !== undefined) headers["idempotency-key"] = given.key;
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

function documentPanelFake(): Fake {
  const scenario = shellScenario();
  return fake(scenario.endpoints, {
    ...scenario.world,
    issues: [
      ...scenario.world.issues,
      {
        key: "CORE-40",
        project: "CORE",
        spec: {
          id: "019a2c02-0000-7000-8000-0000000000aa",
          text: "# Readable sync log",
        },
        title: "Readable sync log",
      },
      { key: "CORE-41", project: "CORE", title: "Issue without a document" },
    ],
  });
}

const CHECK_IN_QUERY = "?include=check_in&exclude=artifacts";

test.each([
  ["CORE-12", "Lease handover", "019a2c01-0000-7000-8000-00000000d012"],
  ["CORE-40", "Readable sync log", "019a2c02-0000-7000-8000-0000000000aa"],
])("the issue check-in read for %s returns null", async (key, title, spec) => {
  const running = documentPanelFake();
  const read = await call(running, "GET", `/api/v2/issues/${key}${CHECK_IN_QUERY}`);

  expect(read.status).toBe(200);
  expect(read.body).toMatchObject({ check_in: null, key, primary_artifact_id: spec, title });
  expect(read.body).not.toHaveProperty("artifacts");
  expect(read.body).not.toHaveProperty("check_in_reminders");
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });
});

test("the issue check-in read leaves unsupported forms in the fake report", async () => {
  const { running } = shell();
  const path = `/api/v2/issues/CORE-12${CHECK_IN_QUERY}&unsupported_check_in_probe=1`;
  const unsupported = await call(running, "GET", path);
  expect(unsupported.status).toBe(501);
  expect(unsupported.body).toMatchObject({ code: "FAKE_UNANSWERED" });
  const diagnostic = `GET ${path}: unmodelled query: unsupported_check_in_probe`;
  expect(unsupported.body).toHaveProperty("error", diagnostic);

  const unsupportedPaths = [
    "/api/v2/issues/CORE-12?include=check_in",
    "/api/v2/issues/CORE-12?include=check_in_reminders&exclude=artifacts",
    `/api/v2/issues/CORE-12${CHECK_IN_QUERY}&include=check_in`,
    `/api/v2/issues/CORE-40${CHECK_IN_QUERY}`,
  ];
  for (const unsupportedPath of unsupportedPaths) {
    const read = await call(running, "GET", unsupportedPath);
    expect(read.status).toBe(501);
    expect(read.body).toMatchObject({ code: "FAKE_UNANSWERED" });
  }
  const measured = await report(running);
  expect(measured.checked).toBe(0);
  expect(measured.offContract).toEqual([]);
  expect(measured.unanswered).toHaveLength(5);
  expect(measured.unanswered).toContain(diagnostic);
  for (const unsupportedPath of unsupportedPaths) {
    expect(measured.unanswered.some((entry) => entry.startsWith(`GET ${unsupportedPath}: `))).toBe(
      true
    );
  }
});

test("the issue document panel lists the visible Spec of each known issue", async () => {
  const running = documentPanelFake();
  for (const key of ["CORE-12", "CORE-40"]) {
    const path = `/api/v1/issues/${key}/artifacts`;
    const detail = await readIssue(running, key);
    const artifacts = detail.artifacts ?? [];
    expect(artifacts).toHaveLength(1);
    expect(artifacts[0]).toMatchObject({
      id: detail.primary_artifact_id,
      name: "spec.md",
      ref_key: `${key}/spec`,
      version_count: 1,
    });
    expect(await call(running, "GET", `${path}?versions=latest`)).toEqual({
      body: artifacts,
      status: 200,
    });
    const allVersions = artifacts.map(({ version_count: _count, ...spec }) => spec);
    expect(await call(running, "GET", `${path}?include_deleted=false`)).toEqual({
      body: allVersions,
      status: 200,
    });
  }
  expect(await call(running, "GET", "/api/v1/issues/CORE-41/artifacts")).toEqual({
    body: [],
    status: 200,
  });
  expect(await report(running)).toEqual({ checked: 7, offContract: [], unanswered: [] });
});

test("the issue document panel reads reference counts and reports deliberately unserved reads", async () => {
  const running = documentPanelFake();
  for (const key of ["CORE-12", "CORE-40"]) {
    const path = `/api/v1/issues/${key}/references`;
    for (const query of ["counts=only&versions=latest", "counts=only"]) {
      expect(await call(running, "GET", `${path}?${query}`)).toEqual({
        body: { referenced_by_count: 0, references_count: 0, truncated: false },
        status: 200,
      });
    }
  }
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });

  const unserved = [
    "/api/v1/issues/CORE-999999/artifacts?versions=latest",
    "/api/v1/issues/CORE-999999/references?counts=only&versions=latest",
    "/api/v1/issues/CORE-12/references?direction=in&versions=latest",
  ];
  for (const path of unserved) {
    const response = await call(running, "GET", path);
    expect(response.status).toBe(501);
    expect(response.body).toMatchObject({ code: "FAKE_UNANSWERED" });
  }
  const { unanswered } = await report(running);
  expect(unanswered.map((entry) => entry.split(": ", 1)[0])).toEqual(
    unserved.map((path) => `GET ${path}`)
  );
});

test("the issue document panel refuses invalid list and count query values", async () => {
  const running = documentPanelFake();
  for (const path of [
    "/api/v1/issues/CORE-12/artifacts?versions=all",
    "/api/v1/issues/CORE-12/artifacts?include_deleted=maybe",
    "/api/v1/issues/CORE-12/references?counts=only&versions=all&versions=latest",
    "/api/v1/issues/CORE-12/references?counts=only&direction=in",
  ]) {
    const response = await call(running, "GET", path);
    expect(response.status).toBe(400);
    expect(response.body).toMatchObject({ code: "INVALID_QUERY" });
  }
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });
});

test("a known issue without a thread has empty comment lists and an empty activity page", async () => {
  const scenario = shellScenario();
  const key = "CORE-9";
  const artifact = "019a2c01-0000-7000-8000-00000000d009";
  const running = fake(scenario.endpoints, {
    ...scenario.world,
    threads: scenario.world.threads.filter((thread) => thread.issue.key !== key),
  });
  const path = `/api/v1/issues/${key}/comments`;

  expect((await readIssue(running, key)).key).toBe(key);
  expect(await call(running, "GET", path)).toEqual({ body: [], status: 200 });
  expect(await call(running, "GET", `${path}?artifact=${artifact}`)).toEqual({
    body: [],
    status: 200,
  });
  expect(
    await call(running, "GET", `${path}?artifact=${artifact}&limit=100&order=activity`)
  ).toEqual({
    body: { before: null, remaining: 0, threads: [] },
    status: 200,
  });
  expect(await report(running)).toEqual({ checked: 4, offContract: [], unanswered: [] });

  const unknown = "/api/v1/issues/CORE-999999/comments";
  for (const suffix of ["", "?order=activity"]) {
    const response = await call(running, "GET", `${unknown}${suffix}`);
    expect(response.status).toBe(501);
    expect(response.body).toMatchObject({ code: "FAKE_UNANSWERED" });
  }
  const { unanswered } = await report(running);
  expect(unanswered.map((entry) => entry.split(": ", 1)[0])).toEqual([
    `GET ${unknown}`,
    `GET ${unknown}?order=activity`,
  ]);
});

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

test("another login reads the same issue status and only its own marks", async () => {
  const { running } = shell();

  await mark(running, "CORE-12", { pinned: true });
  await patchIssue(running, "CORE-12", { status: "done" });

  expect(await call(running, "GET", "/api/v1/me/state", { login: "bob" })).toEqual({
    body: {},
    status: 200,
  });
  expect((await readIssue(running, "CORE-12", "bob")).status).toBe("done");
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

test("the stock issue read serves the count-free query without the document and version projections", async () => {
  const { running } = shell();
  const path = "/api/v1/issues/CORE-12";
  const read = await call(running, "GET", `${path}?referenced_by_count=none`);

  expect(read.status).toBe(200);
  expect(read.body).toMatchObject({
    key: "CORE-12",
    primary_artifact_id: "019a2c01-0000-7000-8000-00000000d012",
    referenced_by_count: null,
    artifacts: [
      {
        id: "019a2c01-0000-7000-8000-00000000d012",
        versions: [{ number: 1 }],
      },
    ],
  });
  expect(read.body).not.toHaveProperty("artifact_count");
  const issue = read.body as Result<"/api/v1/issues/{key}", "get">;
  expect(issue.artifacts?.[0]).not.toHaveProperty("version_count");
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });
});

test("the count-free issue read reports missing fixtures and unsupported queries", async () => {
  const { running } = shell();
  const requests = [
    ["/api/v1/issues/CORE-999999?referenced_by_count=none", "issue absent from the fixture"],
    [
      "/api/v1/issues/CORE-12?referenced_by_count=none&artifacts=documents",
      "expected referenced_by_count=none alone or with artifacts=documents and versions=latest",
    ],
    [
      "/api/v1/issues/CORE-12?referenced_by_count=none&unsupported=1",
      "unmodelled query: unsupported",
    ],
  ] as const;
  for (const [path, reason] of requests) {
    expect(await call(running, "GET", path)).toEqual({
      body: { code: "FAKE_UNANSWERED", error: `GET ${path}: ${reason}` },
      status: 501,
    });
  }
  expect(await report(running)).toEqual({
    checked: 0,
    offContract: [],
    unanswered: requests.map(([path, reason]) => `GET ${path}: ${reason}`),
  });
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
      "GET /api/v1/issues/CORE-12: expected referenced_by_count=none alone or with artifacts=documents and versions=latest",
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

test("encoded and literal paths read the same issue, with marks kept per login", async () => {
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
  expect(await readIssue(running, "%43ORE%2D12", "bob")).toMatchObject({
    key: "CORE-12",
    status: "done",
  });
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

test("the pinned list holds the marks with pinned set, in Go's order, each row from the issue's state", async () => {
  const { running } = shell();
  const pinnedList = async () =>
    ((await call(running, "GET", "/api/v1/issues?pinned=true")).body as IssueSummary[]).map(
      ({ closed_at, key, status }) => `${key} ${status} ${closed_at === null ? "open" : "closed"}`
    );

  expect(await pinnedList()).toEqual([]);
  for (const key of ["CORE-12", "INFRA-7", "CORE-9"]) await mark(running, key, { pinned: true });
  expect(await pinnedList()).toEqual([
    "CORE-9 triage open",
    "INFRA-7 triage open",
    "CORE-12 triage open",
  ]);
  await patchIssue(running, "CORE-9", { status: "done" });
  await patchIssue(running, "CORE-12", { status: "backlog" });
  expect(await pinnedList()).toEqual([
    "INFRA-7 triage open",
    "CORE-12 backlog open",
    "CORE-9 done closed",
  ]);
  await mark(running, "INFRA-7", { last_read_seq: 3 });
  expect(await pinnedList()).toHaveLength(3);
  expect(keysOf((await call(running, "GET", "/api/v1/me/state")).body)).toEqual([
    "CORE-12",
    "CORE-9",
    "INFRA-7",
  ]);
  await mark(running, "INFRA-7", { pinned: false });
  expect(await pinnedList()).toEqual(["CORE-12 backlog open", "CORE-9 done closed"]);
  expect((await report(running)).offContract).toEqual([]);

  const even = fake(
    shellScenario().endpoints,
    world({
      issues: [
        { key: "CORE-2", project: "CORE", title: "Second" },
        { key: "CORE-10", project: "CORE", title: "Tenth" },
      ],
    })
  );
  for (const key of ["CORE-2", "CORE-10"]) await mark(even, key, { pinned: true });
  const rows = (await call(even, "GET", "/api/v1/issues?pinned=true")).body as IssueSummary[];
  expect(rows.map(({ key }) => key)).toEqual(["CORE-10", "CORE-2"]);
});

test("the subscriber read answers an issue the scenario lists only among its issues", async () => {
  const given = world({ issues: [{ key: "CORE-1", project: "CORE", title: "Alone" }] });
  const running = fake(issueEndpoints, given);

  const read = (key: string) =>
    call(running, "GET", `/api/v2/issues/${key}/subscribers?limit=200&offset=0&sort=session_id`);
  expect(await read("CORE-1")).toEqual({
    body: { items: [], limit: 200, offset: 0, total: 0 },
    status: 200,
  });
  expect((await read("CORE-2")).status).toBe(501);
});

const QUESTION_AUTHOR = { id: "01a2c0de-0000-7000-8000-000000000001", kind: "session" } as const;
const TWO_QUESTIONS_SPEC = "019a2c01-0000-7000-8000-00000000c021";
const TWO_QUESTIONS: Issue = {
  key: "CORE-21",
  project: "CORE",
  spec: { id: TWO_QUESTIONS_SPEC, text: "# Two questions\n" },
  title: "Two questions",
};

function twoQuestions(): Fake {
  return fake(
    shellScenario().endpoints,
    world({
      issues: [{ key: "CORE-20", project: "CORE", title: "No questions" }, TWO_QUESTIONS],
      projects: [project({ key: "CORE" })],
      signedInAs: person("alice"),
      threads: [
        askThread({
          answer: { by: "alice", selected: ["Yes"] },
          at: "2026-01-01T00:00:02.000Z",
          author: QUESTION_AUTHOR,
          id: "q-answered",
          issue: TWO_QUESTIONS,
          options: ["Yes", "No"],
          question: "Answered?",
          readThrough: 0,
          replies: [{ body: "Thanks.", id: "r-1" }],
        }),
        askThread({
          at: "2026-01-01T00:00:01.000Z",
          author: QUESTION_AUTHOR,
          id: "q-open",
          issue: TWO_QUESTIONS,
          options: ["Yes", "No"],
          question: "Open?",
          readThrough: 0,
          replies: [],
        }),
      ],
    })
  );
}

async function askRows(running: Fake, path: string): Promise<IssueAskRow[]> {
  const read = await call(running, "GET", path);
  expect(read.status).toBe(200);
  return read.body as IssueAskRow[];
}

async function askStates(running: Fake, path: string): Promise<string[]> {
  return (await askRows(running, path)).map((row) => `${row.id} ${row.state}`);
}

test("the asks read lists an issue's questions oldest first, each last reply as Dispatch shows it, and a document's questions only for a document of the issue", async () => {
  const running = twoQuestions();
  const other = "019a2c01-0000-7000-8000-00000000c099";

  expect(await askStates(running, "/api/v1/issues/CORE-20/asks")).toEqual([]);
  for (const query of ["", "?state=", "?state=all"]) {
    expect(await askStates(running, `/api/v1/issues/CORE-21/asks${query}`)).toEqual([
      "q-open open",
      "q-answered answered",
    ]);
  }
  expect(await askStates(running, "/api/v1/issues/CORE-21/asks?state=open")).toEqual([
    "q-open open",
  ]);
  const [answered] = await askRows(running, "/api/v1/issues/CORE-21/asks?state=answered");
  expect(answered?.last_reply).toEqual({
    author: QUESTION_AUTHOR,
    created_at: "2026-01-01T00:00:03.000Z",
  });
  const page = `/api/v1/issues/CORE-21/asks?document=`;
  expect(await askStates(running, `${page}${TWO_QUESTIONS_SPEC}`)).toEqual([]);
  expect(await askStates(running, `${page}${TWO_QUESTIONS_SPEC}&include_issue_open=1`)).toEqual([
    "q-open open",
  ]);
  expect(await askStates(running, `${page}${other}&include_issue_open=1`)).toEqual([]);
  expect(await report(running)).toEqual({ checked: 9, offContract: [], unanswered: [] });
});

test("CORE-40's issue read lists its open question until it is answered", async () => {
  const scenario = conversationScenario();
  const running = fake(scenario.endpoints, scenario.world);

  expect((await readIssue(running, CONVERSATION_KEY, "bob")).open_asks).toMatchObject([
    {
      id: CONVERSATION_IDS.open,
      issue_key: CONVERSATION_KEY,
      question: "How long should the log keep a finished run?",
      state: "open",
    },
  ]);
  const answer = await call(running, "POST", `/api/v1/asks/${CONVERSATION_IDS.open}/answer`, {
    body: { selected: ["A day"] },
    login: "alice",
  });
  expect(answer.status).toBe(200);
  expect((await readIssue(running, CONVERSATION_KEY, "bob")).open_asks).toEqual([]);
  expect(await report(running)).toEqual({ checked: 3, offContract: [], unanswered: [] });
});

test("the Conversation issue read keeps its open question edit time and revision", async () => {
  const scenario = conversationScenario();
  const running = fake(scenario.endpoints, scenario.world);
  const initial = await readIssue(running, CONVERSATION_KEY, "bob");
  const question = "When should the log remove a finished run?";
  const edit = await call(running, "PATCH", `/api/v2/asks/${CONVERSATION_IDS.open}`, {
    body: { question },
    login: "alice",
  });
  expect(edit.status).toBe(200);
  const written = edit.body as Result<"/api/v2/asks/{id}", "patch">;
  expect(written.revision).not.toBe(initial.open_asks?.[0]?.revision);
  expect(written.edited_at).toEqual(expect.any(String));
  expect((await readIssue(running, CONVERSATION_KEY, "bob")).open_asks).toMatchObject([
    {
      edited_at: written.edited_at,
      id: CONVERSATION_IDS.open,
      question,
      revision: written.revision,
      state: "open",
    },
  ]);
  expect(await report(running)).toEqual({ checked: 3, offContract: [], unanswered: [] });
});

const LEASE_ASK = "019a2c01-0000-7000-8000-000000000101";
const LEASE_DETAIL = `/api/v1/asks/${LEASE_ASK}`;
const LEASE_REPLIES = "/api/v1/issues/CORE-12/comments";

async function leaseReplies(running: Fake, login: string) {
  const response = await call(running, "GET", LEASE_DETAIL, { login });
  expect(response.status).toBe(200);
  const detail = response.body as Result<"/api/v1/asks/{id}", "get">;
  expect(detail.ask).toMatchObject({ id: LEASE_ASK, issue_key: "CORE-12", state: "answered" });
  if (!Array.isArray(detail.replies)) throw new Error("the fixture ask returned no reply list");
  return detail.replies;
}

async function postLeaseReply(running: Fake, login: string, body: string) {
  const write = await call(running, "POST", LEASE_REPLIES, {
    login,
    body: { ask_id: LEASE_ASK, body },
  });
  expect(write.status).toBe(201);
  const saved = write.body as Result<"/api/v1/issues/{key}/comments", "post">;
  expect(saved).toMatchObject({ author: { id: login, kind: "user" }, body });
  return saved;
}

test("the installed reply refuses an ask block without storing it and accepts a fenced example", async () => {
  const { running } = shell();
  const before = await leaseReplies(running, "alice");
  const block = ":::ask\nShip now?\n:::";
  const refused = await call(running, "POST", LEASE_REPLIES, {
    body: { ask_id: LEASE_ASK, body: `This must stay unsaved.\n\n${block}` },
    key: "native-ask-block",
  });
  expect(refused.status).toBe(400);
  expect(refused.body).toMatchObject({ code: "DECISION_BLOCK_IN_BODY" });
  expect(await leaseReplies(running, "alice")).toEqual(before);

  const example = `Example only.\n\n~~~markdown\n${block}\n~~~`;
  const saved = await postLeaseReply(running, "alice", example);
  expect((await leaseReplies(running, "alice")).at(-1)).toMatchObject({
    id: saved.id,
    body: example,
  });
  expect((await report(running)).offContract).toEqual([]);
});

test.each([
  ["an ask followed by a setext underline", ":::ask\nShip now?\n:::\n---"],
  ["an ask with a quoted brace", ':::ask{title="x}y"}\nShip now?\n:::'],
  ["an ask with a nested label", ":::ask[a [b] c]\nShip now?\n:::"],
  ["an ask with an escaped label", ":::ask[a \\] b]\nShip now?\n:::"],
])("the installed reply refuses %s without storing it", async (_description, body) => {
  const { running } = shell();
  const before = await leaseReplies(running, "alice");
  const refused = await call(running, "POST", LEASE_REPLIES, {
    body: { ask_id: LEASE_ASK, body },
  });
  expect(refused.status).toBe(400);
  expect(refused.body).toMatchObject({ code: "DECISION_BLOCK_IN_BODY" });
  expect(await leaseReplies(running, "alice")).toEqual(before);
  expect((await report(running)).offContract).toEqual([]);
});

test.each([
  ["an indented continuation", "Example:\n    :::ask\n    Ship now?\n    :::"],
  ["a malformed attribute", ":::ask{a=}\nShip now?\n:::"],
])("the installed reply saves %s as text", async (_description, body) => {
  const { running } = shell();
  const saved = await postLeaseReply(running, "alice", body);
  expect((await leaseReplies(running, "alice")).at(-1)).toMatchObject({ id: saved.id, body });
  expect((await report(running)).offContract).toEqual([]);
});

test("the installed reply is visible to another reader of the same ask", async () => {
  const { running } = shell();
  const before = await leaseReplies(running, "bob");
  const saved = await postLeaseReply(running, "alice", "A reply for the next reader.");
  const after = await leaseReplies(running, "bob");
  expect(after.slice(0, -1)).toEqual(before);
  expect(after.at(-1)).toMatchObject({ id: saved.id, body: saved.body, author: saved.author });
  expect((await report(running)).offContract).toEqual([]);
});

test("the installed reply does not reach a separate fake started with the same world", async () => {
  const scenario = shellScenario();
  const first = fake(scenario.endpoints, scenario.world);
  const second = fake(scenario.endpoints, scenario.world);
  const before = await leaseReplies(second, "alice");
  const saved = await postLeaseReply(first, "alice", "A reply for the first fake only.");
  expect((await leaseReplies(first, "alice")).at(-1)).toMatchObject({ id: saved.id });
  expect(await leaseReplies(second, "alice")).toEqual(before);
  expect(await leaseReplies(second, "bob")).toEqual(before);
});

test("the installed reply gives each reader the saved author and time in last_reply", async () => {
  const { running } = shell();
  const saved = await postLeaseReply(running, "alice", "The newest reply.");
  for (const login of ["alice", "bob"]) {
    for (const suffix of ["", "?state=answered"]) {
      const response = await call(running, "GET", `/api/v1/issues/CORE-12/asks${suffix}`, {
        login,
      });
      expect(response.status).toBe(200);
      const rows = response.body as IssueAskRow[];
      expect(rows.find((ask) => ask.id === LEASE_ASK)?.last_reply).toEqual({
        author: saved.author,
        created_at: saved.created_at,
      });
    }
  }
  expect((await report(running)).offContract).toEqual([]);
});

test("the asks read refuses a state, a document and include_issue_open as Dispatch refuses them, in its order", async () => {
  const running = twoQuestions();
  const path = "/api/v1/issues/CORE-21/asks?";
  const refused = (error: string, code = "INVALID_QUERY") => ({
    body: { code, error },
    status: 400,
  });
  const document = "document must be one full document ID without thread pagination";
  const issueOpen = "include_issue_open=1 requires document and state=all";

  for (const query of ["state=closed", "state=closed&document=x"]) {
    expect(await call(running, "GET", `${path}${query}`)).toEqual(
      refused("state must be all, open, or answered", "INVALID_ASK_STATE")
    );
  }
  for (const query of [
    "document=x",
    `document=${TWO_QUESTIONS_SPEC.toUpperCase()}`,
    `document=${TWO_QUESTIONS_SPEC}&document=${TWO_QUESTIONS_SPEC}`,
    "document=x&include_issue_open=2",
  ]) {
    expect(await call(running, "GET", `${path}${query}`)).toEqual(refused(document));
  }
  for (const query of [
    "include_issue_open=1",
    `document=${TWO_QUESTIONS_SPEC}&include_issue_open=true`,
    `document=${TWO_QUESTIONS_SPEC}&include_issue_open=1&state=open`,
    `document=${TWO_QUESTIONS_SPEC}&include_issue_open=1&include_issue_open=1`,
  ]) {
    expect(await call(running, "GET", `${path}${query}`)).toEqual(refused(issueOpen));
  }
  expect((await report(running)).offContract).toEqual([]);
});

test("Close issue withdraws the open questions in every read of them, and Reopen restores them", async () => {
  const running = twoQuestions();
  const pinnedAsks = async () =>
    ((await call(running, "GET", "/api/v1/issues?pinned=true")).body as IssueSummary[]).map(
      ({ key, open_asks }) => `${key} ${open_asks}`
    );
  await mark(running, "CORE-21", { pinned: true });

  expect((await readIssue(running, "CORE-21")).open_asks?.map(({ id }) => id)).toEqual(["q-open"]);
  expect(await pinnedAsks()).toEqual(["CORE-21 1"]);
  expect((await patchIssue(running, "CORE-21", { status: "done" })).status).toBe(200);

  expect(await askStates(running, "/api/v1/issues/CORE-21/asks")).toEqual([
    "q-open resolved",
    "q-answered answered",
  ]);
  expect(await askStates(running, "/api/v1/issues/CORE-21/asks?state=open")).toEqual([]);
  const [withdrawn] = await askRows(running, "/api/v1/issues/CORE-21/asks");
  const closed = await readIssue(running, "CORE-21");
  expect(withdrawn?.resolution).toEqual({
    actor: { id: "alice", kind: "user", proven: true },
    at: closed.closed_at ?? "",
    kind: "withdrawn",
    reason: "Withdrawn by the close of CORE-21.",
  });
  expect(closed.open_asks).toEqual([]);
  expect(await pinnedAsks()).toEqual(["CORE-21 0"]);
  const detail = await call(running, "GET", "/api/v1/asks/q-open");
  expect((detail.body as { ask: IssueAskRow }).ask).toMatchObject({ state: "resolved" });
  expect((await patchIssue(running, "CORE-21", { status: "backlog" })).status).toBe(200);
  expect(await askStates(running, "/api/v1/issues/CORE-21/asks?state=open")).toEqual([
    "q-open open",
  ]);
  expect((await readIssue(running, "CORE-21")).open_asks?.map(({ id }) => id)).toEqual(["q-open"]);
  expect((await report(running)).offContract).toEqual([]);
});

test("the Threads tab's reads answer an issue with no events or handoffs, and refuse as Dispatch refuses", async () => {
  const { running } = shell();
  const ask = "019a2c01-0000-7000-8000-000000000101";
  const get = (path: string) => call(running, "GET", path);
  const invalid = (error: string, code = "INVALID_QUERY") => ({
    body: { code, error },
    status: 400,
  });
  const events = "/api/v1/issues/CORE-12/events";
  const comments = "/api/v1/issues/CORE-12/comments";

  for (const query of [
    "?after=0&limit=1",
    "?limit=1&order=desc",
    "?limit=200&order=%20desc%20",
    "?before=3&limit=%2B200",
    "?after=&limit=",
  ]) {
    expect(await get(`${events}${query}`)).toEqual({ body: [], status: 200 });
  }
  expect(await get(`${events}?before=%20`)).toEqual(
    invalid("before must be an integer from 0 to 2147483647")
  );
  for (const after of ["2147483648", "-1", "one", "%201"]) {
    expect(await get(`${events}?after=${after}`)).toEqual(
      invalid("after must be an integer from 0 to 2147483647")
    );
  }
  expect(await get(`${events}?order=newest`)).toEqual(invalid("order must be asc or desc"));
  for (const limit of ["0", "201", "ten", "%EF%BB%BF", "%201"]) {
    expect(await get(`${events}?limit=${limit}`)).toEqual(
      invalid("limit must be between 1 and 200")
    );
  }
  expect(await get(`${events}?after=1&order=desc`)).toEqual(
    invalid("after cannot be combined with before or order=desc")
  );
  expect(await get(`${comments}?person=in&limit=20&order=activity`)).toEqual({
    body: { before: null, remaining: 0, threads: [] },
    status: 200,
  });
  expect(await get(`${comments}?limit=20`)).toEqual(
    invalid("limit must be absent without order=activity; with it, one integer from 1 to 100")
  );
  expect(await get(`${comments}?person=in`)).toEqual(
    invalid("person must be absent without order=activity; with it, one value: in or none")
  );
  expect(await get(`${comments}?before=x`)).toEqual(
    invalid(
      "before must be absent without order=activity; with it, one position: a UTC timestamp with " +
        "six fractional digits and Z, a comma, and a lower-case UUID"
    )
  );
  expect(await get(`${comments}?order=newest`)).toEqual(invalid("order must be activity"));
  expect(await get(`${comments}?order=activity&order=activity`)).toEqual(
    invalid("order must be activity")
  );
  expect(await get(`${comments}?order=activity&limit=101`)).toEqual(
    invalid("limit must be one integer from 1 to 100")
  );
  expect(await get(`${comments}?order=activity&person=out`)).toEqual(
    invalid("person must be one value: in or none")
  );
  expect(await get(`/api/v1/comments/${ask}`)).toEqual({
    body: { code: "NOT_FOUND", error: "not found" },
    status: 404,
  });
  expect(await get("/api/v1/comments/7430fab")).toEqual(
    invalid(
      "comment id must be a whole uuid or a unique prefix of 8 characters or more",
      "COMMENT_ID_INPUT"
    )
  );
  for (const spelled of [
    ask,
    ask.toUpperCase(),
    ask.replaceAll("-", ""),
    `{${ask}}`,
    `urn:uuid:${ask}`,
  ]) {
    expect(await get(`/api/v1/handoffs/${encodeURIComponent(spelled)}`)).toEqual({
      body: { code: "HANDOFF_NOT_FOUND", error: `handoff ${ask} not found` },
      status: 404,
    });
  }
  for (const id of ["not-a-uuid", "not_a_uuid", "7430fab"]) {
    expect(await get(`/api/v1/handoffs/${id}`)).toEqual(
      invalid("handoff id must be a full uuid", "HANDOFF_ID_INPUT")
    );
  }
  for (const path of [
    `${events}?ids=1`,
    "/api/v1/comments/019a2c01",
    "/api/v1/issues/CORE-404/events?limit=1&order=desc",
    "/api/v1/issues/CORE-404/comments",
  ]) {
    expect((await get(path)).status).toBe(501);
  }
  const seen = await report(running);
  expect(seen.offContract).toEqual([]);
  expect(seen.unanswered).toHaveLength(4);
});

test("Close issue and Reopen append their events, with each withdrawn or restored question first, and the events read pages them as Dispatch does", async () => {
  const running = twoQuestions();
  const events = async (query = "") =>
    (
      (await call(running, "GET", `/api/v1/issues/CORE-21/events${query}`)).body as {
        seq: number;
        type: string;
        payload: { changed?: string[]; status?: string; id?: string };
      }[]
    ).map(({ payload, seq, type }) =>
      [seq, type, payload.id ?? `${payload.status} ${payload.changed?.join(",")}`].join(" ")
    );

  expect(await events()).toEqual([]);
  await patchIssue(running, "CORE-21", { status: "done" });
  await patchIssue(running, "CORE-21", { status: "backlog" });
  await patchIssue(running, "CORE-21", { status: "todo" });

  expect(await events()).toEqual([
    "1 ask.resolved q-open",
    "2 issue.closed done status,closed_at",
    "3 ask.opened q-open",
    "4 issue.updated backlog status,closed_at",
    "5 issue.updated todo status",
  ]);
  expect((await readIssue(running, "CORE-21")).last_seq).toBe(5);
  expect(await events("?after=3&limit=1")).toEqual(["4 issue.updated backlog status,closed_at"]);
  expect(await events("?limit=2&order=desc")).toEqual([
    "5 issue.updated todo status",
    "4 issue.updated backlog status,closed_at",
  ]);
  expect(await events("?before=3")).toEqual([
    "2 issue.closed done status,closed_at",
    "1 ask.resolved q-open",
  ]);
  const [closed] = (await call(running, "GET", "/api/v1/issues/CORE-21/events?after=1&limit=1"))
    .body as { actor: unknown; notify: boolean; payload: Record<string, unknown> }[];
  expect(closed).toMatchObject({
    actor: { id: "alice", kind: "user", proven: true },
    notify: true,
    payload: {
      close: {
        actor: { id: "alice", kind: "user", proven: true },
        disposition: "ordinary",
        request_id: null,
      },
      closed_by_person: true,
      key: "CORE-21",
    },
  });
  expect((await report(running)).offContract).toEqual([]);
});

test.each([false, true])(
  "Conversation Close and Reopen publish the changed question with retracted sibling=%s",
  async (withRetraction) => {
    const scenario = conversationScenario();
    const running = fake(scenario.endpoints, scenario.world);
    if (withRetraction) {
      const created = await call(running, "POST", `/api/v2/issues/${CONVERSATION_KEY}/asks`, {
        body: { question: "Should we postpone the sync?", under: `dispatch://${CONVERSATION_KEY}` },
      });
      expect(created.status).toBe(201);
      const { id } = created.body as { id: string };
      const retracted = await call(running, "POST", `/api/v1/asks/${id}/resolve`, {
        body: { kind: "retracted", reason: "The meeting is cancelled." },
      });
      expect(retracted.status).toBe(200);
    }
    const { last_seq: before } = await readIssue(running, CONVERSATION_KEY);
    if (typeof before !== "number") throw new Error("Expected the issue sequence");
    expect((await patchIssue(running, CONVERSATION_KEY, { status: "done" })).status).toBe(200);
    expect((await patchIssue(running, CONVERSATION_KEY, { status: "backlog" })).status).toBe(200);
    const result = await call(running, "GET", `/api/v1/issues/${CONVERSATION_KEY}/events`, {
      login: "bob",
    });
    expect(result.status).toBe(200);
    expect(result.body).toMatchObject([
      {
        payload: {
          id: CONVERSATION_IDS.open,
          resolution: { kind: "withdrawn" },
          state: "resolved",
        },
        seq: before + 1,
        type: "ask.resolved",
      },
      { seq: before + 2, type: "issue.closed" },
      {
        payload: { id: CONVERSATION_IDS.open, state: "open" },
        seq: before + 3,
        type: "ask.opened",
      },
      { seq: before + 4, type: "issue.updated" },
    ]);
    const events = result.body as { payload: Record<string, unknown>; type: string }[];
    expect(events.find(({ type }) => type === "ask.opened")?.payload).not.toHaveProperty(
      "resolution"
    );
    expect((await readIssue(running, CONVERSATION_KEY, "bob")).last_seq).toBe(before + 4);
    expect(await report(running)).toEqual({
      checked: withRetraction ? 7 : 5,
      offContract: [],
      unanswered: [],
    });
  }
);

test("keyed Close replays only for the same request and login, and another Close sees the closed issue", async () => {
  const { running } = shell();
  const close = (key = "close-once", login = "alice", status = "done") =>
    fetch(`${running.url}/api/v1/issues/CORE-12`, {
      body: JSON.stringify({ status }),
      headers: {
        "content-type": "application/json",
        cookie: `dispatch_fake_login=${login}`,
        "idempotency-key": key,
        origin: running.url,
      },
      method: "PATCH",
    });

  const first = await close();
  expect(first.status).toBe(200);
  expect(first.headers.get("idempotency-key")).toBe("close-once");
  expect(first.headers.get("idempotency-replayed")).toBeNull();
  const firstBody = await first.text();
  expect(JSON.parse(firstBody)).toMatchObject({ key: "CORE-12", status: "done" });

  const repeated = await close();
  expect(repeated.status).toBe(200);
  expect(repeated.headers.get("idempotency-key")).toBe("close-once");
  expect(repeated.headers.get("idempotency-replayed")).toBe("?1");
  expect(await repeated.text()).toBe(firstBody);

  const changed = await close("close-once", "alice", "todo");
  expect(changed.status).toBe(422);
  expect(changed.headers.get("idempotency-key")).toBe("close-once");
  expect(changed.headers.get("idempotency-replayed")).toBeNull();
  expect(await changed.json()).toEqual({
    code: "KEY_REUSED",
    error:
      'Idempotency-Key "close-once" was already used for a different request; this request was not run: a changed request needs a new key',
  });

  const closed = { code: "ISSUE_CLOSED", error: "issue is closed" };
  const bob = await close("close-once", "bob");
  expect(bob.status).toBe(409);
  expect(bob.headers.get("idempotency-key")).toBe("close-once");
  expect(bob.headers.get("idempotency-replayed")).toBeNull();
  expect(await bob.json()).toEqual(closed);

  const fresh = await close("close-twice");
  expect(fresh.status).toBe(409);
  expect(fresh.headers.get("idempotency-key")).toBe("close-twice");
  expect(fresh.headers.get("idempotency-replayed")).toBeNull();
  expect(await fresh.json()).toEqual(closed);
  const repeatedRefusal = await close("close-twice");
  expect(repeatedRefusal.status).toBe(409);
  expect(repeatedRefusal.headers.get("idempotency-replayed")).toBe("?1");
  expect(await repeatedRefusal.json()).toEqual(closed);
  for (const login of ["alice", "bob"]) {
    expect(await readIssue(running, "CORE-12", login)).toMatchObject({
      last_seq: 1,
      status: "done",
    });
  }
});

test("a mark PUT that writes an integer member as a decimal is left unmodelled, as Go's decoder refuses it", async () => {
  const { running } = shell();
  const path = "/api/v1/me/issues/CORE-12/state";

  for (const rawBody of ['{"seq":1.0}', '{"last_read_seq":1e0}', '{"seq":10E-1}']) {
    expect((await call(running, "PUT", path, { rawBody })).status).toBe(501);
  }
  expect(
    await call(running, "PUT", path, { rawBody: '{"seq":1,"dismissed":["row 1.0","2e5"]}' })
  ).toEqual({
    body: { dismissed: ["row 1.0", "2e5"], last_read_seq: 0, pinned: false, seq: 1 },
    status: 200,
  });
  expect((await report(running)).unanswered).toEqual([
    "PUT /api/v1/me/issues/CORE-12/state: unmodelled number: Dispatch reads only integer tokens here",
  ]);
});

const SHELL_SPECS = [
  ["CORE-12", "019a2c01-0000-7000-8000-00000000d012"],
  ["INFRA-7", "019a2c01-0000-7000-8000-00000000e007"],
  ["CORE-9", "019a2c01-0000-7000-8000-00000000d009"],
] as const;

const SHELL_BLOCKS: Record<string, readonly (readonly [string, number, number])[]> = {
  "CORE-12": [
    ["heading", 0, 16],
    ["bullet_list", 18, 68],
    ["paragraph", 24, 54],
    ["paragraph", 61, 68],
  ],
  "CORE-9": [
    ["heading", 0, 23],
    ["bullet_list", 25, 60],
    ["paragraph", 31, 60],
  ],
  "INFRA-7": [
    ["heading", 0, 16],
    ["bullet_list", 18, 57],
    ["paragraph", 24, 57],
  ],
};

interface ListedBlock {
  readonly from: number;
  readonly id: string;
  readonly references: unknown;
  readonly to: number;
  readonly token: string;
  readonly type: string;
}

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
        blocks: SHELL_BLOCKS[key]?.map(([type, from, to]) => ({
          from,
          id: expect.stringMatching(
            /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/u
          ),
          references: { asks: 0, comments: 0 },
          to,
          token: expect.stringMatching(/^sha256:[0-9a-f]{64}$/u),
          type,
        })),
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

test("the Decisions tab reads the stock lease question and its saved selection", async () => {
  const { running, world: held } = shell();
  const question = "The lease handover passed its checks. Ship it to the merge queue now?";
  const ref = `dispatch://CORE-12/ask/${LEASE_ASK}`;
  const path = "/api/v1/issues/CORE-12/decisions";
  const read = await call(running, "GET", path);
  expect(read.status).toBe(200);
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });

  changeIssueState(held, "CORE-12", { conversationNodes: true });
  const switched = await call(running, "GET", path);
  expect(switched.status).toBe(501);
  expect(switched.body).toMatchObject({ code: "FAKE_UNANSWERED" });
  expect((await report(running)).unanswered).toHaveLength(1);

  expect(read).toMatchObject({
    body: {
      decisions: [{ asks: [LEASE_ASK], kind: "person", ref, text: question }],
      document: null,
      entries: [
        {
          answer_state: "answered",
          answered_by: "alice",
          document: null,
          node: { id: LEASE_ASK, kind: "ask" },
          question,
          ref,
          selected: ["Ship"],
          state: "live",
        },
      ],
      open_questions: [],
    },
    status: 200,
  });
});

test("full Decisions keeps issue questions separate from Spec marks and refuses unsupported reads", async () => {
  const running = twoQuestions();
  const path = "/api/v1/issues/CORE-21/decisions";
  expect(await call(running, "GET", path)).toMatchObject({
    body: {
      decisions: [{ asks: ["q-answered"], kind: "person" }],
      document: null,
      entries: [
        { answer_state: "open", node: { id: "q-open", kind: "ask" }, question: "Open?" },
        {
          answer_state: "answered",
          node: { id: "q-answered", kind: "ask" },
          question: "Answered?",
          selected: ["Yes"],
        },
      ],
      open_questions: [],
    },
    status: 200,
  });
  expect(await call(running, "GET", `${path}?view=spec-marks`)).toEqual({
    body: { decisions: [], document: null, entries: [], open_questions: [] },
    status: 200,
  });
  for (const unsupported of [`${path}?limit=1`, "/api/v1/issues/CORE-404/decisions"]) {
    expect(await call(running, "GET", unsupported)).toMatchObject({
      body: { code: "FAKE_UNANSWERED" },
      status: 501,
    });
  }
  const seen = await report(running);
  expect(seen.offContract).toEqual([]);
  expect(seen.unanswered).toHaveLength(2);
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

test("the Spec tab's part_of read answers each spec's node with one edge for each block its blocks read lists, and refuses as Dispatch refuses", async () => {
  const { running, world: given } = shell();
  const read = (query: string, headers?: Record<string, string>) =>
    call(running, "GET", `/api/v1/references?${query}`, { headers });
  const invalid = (code: string, error: string) => ({ body: { code, error }, status: 400 });

  for (const [key, spec] of SHELL_SPECS) {
    const text = given.issues.find((issue) => issue.key === key)?.spec?.text ?? "";
    const blocks = (await call(running, "GET", `/api/v2/artifacts/${spec}?include=blocks`))
      .body as {
      blocks: ListedBlock[];
      created_at: string;
      created_by: unknown;
      latest_version: number;
      latest_version_at: string;
      project: string;
    };
    const document = `dispatch://${key}/spec`;
    const node = {
      changed_at: blocks.latest_version_at,
      changed_by: [blocks.created_by],
      id: spec,
      issue_key: key,
      kind: "artifact",
      made_at: blocks.created_at,
      made_by: [blocks.created_by],
      parent: { id: key, kind: "issue", question_document: null, ref: `dispatch://${key}` },
      parent_version: null,
      project: blocks.project,
      question_document: spec,
      ref: document,
      state: "live",
      visibility: "project",
    };
    const edges = [...blocks.blocks]
      .sort((left, right) => (left.id < right.id ? -1 : 1))
      .map((block) => ({
        created_at: blocks.latest_version_at,
        direction: "in",
        excerpt: { block_id: block.id, text: text.slice(block.from, block.to) },
        kind: "part_of",
        node: {
          block_id: block.id,
          changed_at: blocks.latest_version_at,
          changed_by: [blocks.created_by],
          changed_version: blocks.latest_version,
          document,
          id: `${key}/spec#${block.id}`,
          issue_key: key,
          kind: "block",
          made_at: blocks.latest_version_at,
          made_by: [blocks.created_by],
          parent: { id: spec, kind: "artifact", question_document: spec, ref: document },
          parent_version: blocks.latest_version,
          project: blocks.project,
          ref: `${document}#b-${block.id}`,
          state: "live",
          visibility: "project",
        },
        source_seq: null,
      }));
    const to = `to=${encodeURIComponent(document)}`;
    expect(edges).toHaveLength(SHELL_BLOCKS[key]?.length ?? -1);
    expect(await read(`kind=part_of&${to}`)).toEqual({ body: { edges, node }, status: 200 });
    const treed = (await read(`kind=part_of&${to}`, { "dispatch-trees": "1" })).body as {
      edges: { excerpt: { text_tree?: { type: string } } }[];
    };
    expect(treed.edges.map((edge) => edge.excerpt.text_tree?.type)).toEqual(edges.map(() => "doc"));
    for (const query of [`${to}&view=node`, `${to}&kind=part_of&view=node`]) {
      expect({ query, read: await read(query) }).toEqual({
        query,
        read: { body: { edges: [], node }, status: 200 },
      });
    }
  }
  const to = `to=${encodeURIComponent("dispatch://CORE-12/spec")}`;
  for (const query of [
    "kind=part_of",
    "to=%20&from=%C2%85",
    `${to}&from=dispatch%3A%2F%2FCORE-12`,
  ]) {
    expect(await read(query)).toEqual(
      invalid("INVALID_REFERENCE", "exactly one of to or from is required")
    );
  }
  expect(await read(`${to}&kind=part_of&dependency_kind=build&dependency_kind=build`)).toEqual(
    invalid("INVALID_QUERY", "dependency_kind is given 2 times; it takes one value")
  );
  expect(await read(`${to}&kind=part_of&dependency_kind=both&since=-1`)).toEqual(
    invalid("INVALID_QUERY", 'dependency_kind takes build, runtime; "both" is none of them')
  );
  for (const since of ["-1", "one", "1.0", "9223372036854775808"]) {
    expect(await read(`${to}&kind=part_of&since=${since}&view=all`)).toEqual(
      invalid("INVALID_SINCE", "since must be an event id")
    );
  }
  for (const view of ["view=all", "view=node&view=node"]) {
    expect(await read(`${to}&kind=part_of&${view}`)).toEqual(
      invalid("INVALID_QUERY", "view must be given once, as node")
    );
  }
  for (const query of [
    `${to}&kind=mentions&view=node`,
    `${to}&kind=part_of&since=%C2%859223372036854775807`,
    `${to}&kind=part_of&dependency_kind=runtime`,
    to,
    `${to}&kind=part_of,depends_on`,
    `from=${encodeURIComponent("dispatch://CORE-12/spec")}&kind=part_of`,
    `to=${encodeURIComponent("dispatch://CORE-404/spec")}&kind=part_of`,
    `to=${encodeURIComponent("dispatch://CORE-12")}&kind=part_of`,
  ]) {
    expect({ query, status: (await read(query)).status }).toEqual({ query, status: 501 });
  }
  const seen = await report(running);
  expect(seen.offContract).toEqual([]);
  expect(seen.unanswered).toHaveLength(8);
});

test("a spec's part_of read names the document and returns one incoming edge per block", async () => {
  const key = "CORE-21";
  const spec = "019a2c01-0000-7000-8000-00000000d021";
  const document = `dispatch://${key}/spec`;
  const running = fake(
    shellScenario().endpoints,
    world({
      issues: [
        {
          key,
          project: "CORE",
          spec: { id: spec, text: "# Plan\n\nClosing paragraph.\n" },
          title: "Plan",
        },
      ],
      projects: [project({ key: "CORE" })],
    })
  );
  const response = await call(
    running,
    "GET",
    `/api/v1/references?to=${encodeURIComponent(document)}&kind=part_of`
  );
  expect(response).toMatchObject({
    body: { node: { id: spec, issue_key: key, kind: "artifact", ref: document } },
    status: 200,
  });
  const { edges } = response.body as Result<"/api/v1/references", "get">;
  if (edges === null) throw new Error("Expected the Spec block edges");
  expect(edges.map((edge) => edge.excerpt?.text).sort()).toEqual(["# Plan", "Closing paragraph."]);
  for (const edge of edges) {
    const block = edge.excerpt?.block_id;
    expect(block).toEqual(expect.any(String));
    expect(edge).toMatchObject({
      direction: "in",
      kind: "part_of",
      node: {
        block_id: block,
        document,
        id: `${key}/spec#${block}`,
        kind: "block",
        parent: { id: spec, kind: "artifact", ref: document },
        parent_version: 1,
        ref: `${document}#b-${block}`,
      },
    });
  }
  expect(new Set(edges.map((edge) => edge.node.id)).size).toBe(2);
  expect(await report(running)).toEqual({ checked: 1, offContract: [], unanswered: [] });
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
