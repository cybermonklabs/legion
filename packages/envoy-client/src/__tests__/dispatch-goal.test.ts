import { afterAll, beforeAll, beforeEach, expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { DispatchClient, type IssueGoal } from "../dispatch-http";

const ISSUE = "DSP-1";
const ISSUE_ROOT = `/api/v2/issues/${ISSUE}`;
const ROUTE = `${ISSUE_ROOT}/goal`;
const SESSION = "session-1";
const TOKEN = fixtureSecret("dsp");
const AT = "2026-01-01T00:00:00Z";
const PERSON = { kind: "user", id: "ada@example.com", proven: true };
const GOAL = {
  goal_id: "goal/one & two",
  issue: ISSUE,
  holder: { kind: "session", session_id: SESSION },
  started_by: PERSON,
  started_at: AT,
  ended_at: null,
  end_reason: null,
  objective: {
    title: "Ship the draft",
    spec: { link: "dispatch://DSP-1/spec", version: null },
    plan_link: "dispatch://DSP-1/artifact/plan-md",
  },
} satisfies NonNullable<IssueGoal["goal"]>;
const ITEMS = {
  legion_managed: false,
  goal: GOAL,
  items: [
    {
      item_id: "item-1",
      issue: ISSUE,
      block_id: "review",
      kind: "owner",
      title: "Review the draft",
      state: "done",
      evidence_url: "https://example.com/result",
      revision: 2,
      updated_at: AT,
      updated_by: PERSON,
    },
  ],
  closed: { done: 1, dropped: 0 },
  latest_check_in: null,
};
const LOCAL_END = { session_id: SESSION, kind: "drop" as const, host_goal_id: "host-goal-1" };
const LAST_END = { goal_id: "goal-1", ...LOCAL_END, recorded_at: AT };
const MEASURES_PATH = "/api/v2/goal-measures";
const REPORT_END = "2026-01-02T00:00:00Z";
const MEASURES = {
  removals: [],
  late_waits: [],
  unconfirmed_drops: [],
  hand_offs: [],
  early_local_ends: [{ ...LAST_END, issue: ISSUE }],
  open_at_end: [],
};

interface Sent {
  method: string;
  path: string;
  key: string | null;
  contentType: string | null;
  body: string;
}

const requests: Sent[] = [];
const makeDirectory = temporaryDirectories("dispatch-goal");
let stateDir: string;
let active = true;
let interrupted = false;
let server: Bun.Server<undefined>;

beforeAll(() => {
  server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: keyedLayer(
      async (request: Request) => {
        const url = new URL(request.url);
        const { method } = request;
        const path = url.pathname + url.search;
        requests.push({
          method,
          path,
          key: request.headers.get(IDEMPOTENCY_KEY_HEADER),
          contentType: request.headers.get("Content-Type"),
          body: await request.text(),
        });
        if (method === "GET" && path === ROUTE) {
          return Response.json({ goal: active ? GOAL : null });
        }
        if (method === "GET" && path === `${ISSUE_ROOT}/items`) return Response.json(ITEMS);
        if (method === "GET" && url.pathname === MEASURES_PATH) {
          if (url.searchParams.get("from") === "tomorrow") {
            return Response.json(
              { code: "INVALID_QUERY", error: "from must be RFC3339 UTC" },
              { status: 400 }
            );
          }
          return Response.json(MEASURES);
        }
        if (method === "PUT" && path === ROUTE) return Response.json({ goal: GOAL });
        if (method === "DELETE" && url.pathname === ROUTE) {
          if (interrupted) {
            return Response.json(
              { code: "GOAL_CHANGED", error: "The current goal changed." },
              { status: 409 }
            );
          }
          interrupted = true;
          return Response.json(
            { code: "INTERNAL", error: "The answer was lost." },
            { status: 500 }
          );
        }
        if (method === "GET" && path === "/api/v2/sessions/session%2Fone/goals") {
          return Response.json({
            goals: [{ goal: GOAL, relation: "item_holder", item_ids: ["item-1"] }],
          });
        }
        if (method === "POST" && path === "/api/v2/goals/goal-1/local-ends") {
          return Response.json(LAST_END);
        }
        return Response.json({ error: `Unexpected ${method} ${path}` }, { status: 400 });
      },
      { judged: (response) => response.status !== 400 }
    ),
  });
});
afterAll(() => server?.stop(true));
beforeEach(() => {
  requests.length = 0;
  active = true;
  interrupted = false;
  stateDir = makeDirectory();
});

function run(...argv: string[]) {
  return runCLI("goal", ...argv);
}

async function runCLI(...argv: string[]) {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: SESSION,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: () => {
        throw new Error("No file expected.");
      },
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

test("goal start maps --session to a keyed PUT, but omission sends no JSON content type", async () => {
  const explicit = await run(
    "start",
    "--issue",
    ISSUE,
    "--session",
    SESSION,
    "--idempotency-key",
    "start-one"
  );
  expect(explicit.code, explicit.stderr).toBe(0);
  expect(JSON.parse(explicit.stdout)).toEqual({ goal: GOAL });
  const architect = await run("start", "--issue", ISSUE);
  expect(architect.code, architect.stderr).toBe(0);
  expect(requests).toEqual([
    {
      method: "PUT",
      path: ROUTE,
      key: "start-one",
      contentType: "application/json",
      body: '{"session_id":"session-1"}',
    },
    { method: "PUT", path: ROUTE, key: expect.any(String), contentType: null, body: "" },
  ]);
});

test("goal start refuses an empty session without contacting Dispatch", async () => {
  const result = await run("start", "--issue", ISSUE, "--session=");
  expect(result.code).toBe(2);
  expect(result.stdout).toContain("--session");
  expect(requests).toEqual([]);
});

test("goal stop reads once and keeps the observed goal id and key when retrying DELETE", async () => {
  const result = await run("stop", "--issue", ISSUE);
  expect(result.code, result.stdout + result.stderr).toBe(1);
  expect(result.stdout).toContain("GOAL_CHANGED");
  expect(requests.map(({ method, path }) => ({ method, path }))).toEqual([
    { method: "GET", path: ROUTE },
    { method: "DELETE", path: `${ROUTE}?goal_id=goal%2Fone+%26+two` },
    { method: "DELETE", path: `${ROUTE}?goal_id=goal%2Fone+%26+two` },
  ]);
  expect(requests[1]?.key).toEqual(expect.any(String));
  expect(requests[2]?.key).toBe(requests[1]?.key);
  expect(requests.slice(1).map(({ contentType, body }) => [contentType, body])).toEqual([
    [null, ""],
    [null, ""],
  ]);
});

test("goal stop does not send DELETE when there is no current goal", async () => {
  active = false;
  const result = await run("stop", "--issue", ISSUE);
  expect(result.code, result.stderr).toBe(0);
  expect(JSON.parse(result.stdout)).toEqual({ goal: null });
  expect(requests.map(({ method, path }) => ({ method, path }))).toEqual([
    { method: "GET", path: ROUTE },
  ]);
});

test("goal stop refuses a manual retry that does not name the original goal", async () => {
  const result = await run("stop", "--issue", ISSUE, "--idempotency-key", "stop-one");
  expect(result.code).toBe(2);
  expect(result.stdout).toContain("--goal-id");
  expect(requests).toEqual([]);
});

test("goal read prints the objective with closed owner items", async () => {
  const result = await run("read", "--issue", ISSUE);
  expect(result.code, result.stderr).toBe(0);
  expect(JSON.parse(result.stdout)).toEqual(ITEMS);
  expect(requests.map(({ method, path }) => ({ method, path }))).toEqual([
    { method: "GET", path: `${ISSUE_ROOT}/items` },
  ]);
});

test("goal-measures sends the requested window and filters and prints only its JSON report", async () => {
  const result = await runCLI(
    "goal-measures",
    "--from",
    AT,
    "--to",
    REPORT_END,
    "--issue",
    ISSUE,
    "--project",
    "DSP",
    "--project",
    "OTHER"
  );
  expect(result.code, result.stderr).toBe(0);
  expect(JSON.parse(result.stdout)).toEqual(MEASURES);
  expect(requests).toEqual([
    {
      method: "GET",
      path: `${MEASURES_PATH}?from=2026-01-01T00%3A00%3A00Z&to=2026-01-02T00%3A00%3A00Z&issue=DSP-1&project=DSP&project=OTHER`,
      key: null,
      contentType: null,
      body: "",
    },
  ]);
});

test("goal-measures requires both bounds and surfaces an invalid window refusal", async () => {
  const missing = await runCLI("goal-measures", "--from", AT);
  expect(missing.code).toBe(2);
  expect(missing.stdout).toContain("--to");
  expect(requests).toEqual([]);

  const invalid = await runCLI("goal-measures", "--from", "tomorrow", "--to", REPORT_END);
  expect(invalid.code).not.toBe(0);
  expect(invalid.stdout + invalid.stderr).toContain("from must be RFC3339 UTC");
  expect(requests.map(({ path }) => path)).toEqual([
    `${MEASURES_PATH}?from=tomorrow&to=2026-01-02T00%3A00%3A00Z`,
  ]);
});

test("the shared client reads session relationships and posts a local-end record", async () => {
  const client = new DispatchClient(server.url.origin, bearerCredential(TOKEN));
  expect(await client.getSessionGoals("session/one")).toEqual({
    goals: [{ goal: GOAL, relation: "item_holder", item_ids: ["item-1"] }],
  });
  expect(await client.recordGoalLocalEnd("goal-1", LOCAL_END)).toEqual(LAST_END);
  expect(requests).toEqual([
    {
      method: "GET",
      path: "/api/v2/sessions/session%2Fone/goals",
      key: null,
      contentType: null,
      body: "",
    },
    {
      method: "POST",
      path: "/api/v2/goals/goal-1/local-ends",
      key: expect.any(String),
      contentType: "application/json",
      body: JSON.stringify(LOCAL_END),
    },
  ]);
});
