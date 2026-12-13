import { afterEach, expect, jest, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { ForceStartRequest, ForceStartResponse } from "@legion/contracts";
import {
  FORCE_START_REQUEST_WINDOW_MS,
  IDEMPOTENCY_KEY_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  type FakeDispatchServer,
  fakeDispatchFetch,
  startFakeDispatch,
} from "../../test/fake-dispatch";
import { gatedWrite } from "../askgate-marker";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool } from "../dispatch-execute";
import { DispatchClient } from "../dispatch-http";

const ID = "01234567-0000-4000-8000-000000000001";
const PATH = "/api/v2/issues/CORE-1/force-start-requests";
const request: ForceStartRequest = {
  actor: { kind: "user", id: "operator@example.com" },
  created_at: "2026-01-01T00:00:00Z",
  credential_kind: "personal_token",
  deadline: "2026-01-01T00:01:00Z",
  issue: "CORE-1",
  labels: ["legion"],
  last_seq: 1,
  project: "CORE",
  request_id: ID,
  scopes: ["force-start"],
};
const outcomes: ForceStartResponse[] = [
  { issue: "CORE-1", request_id: ID, state: "started", generation: 3 },
  {
    issue: "CORE-1",
    request_id: ID,
    state: "refused",
    code: "DESIGN_GATE_CLOSED",
    message: "The design gate is closed.",
  },
  { issue: "CORE-1", request_id: ID, state: "pending" },
];
const makeDirectory = temporaryDirectories("force-start-command");
const servers: FakeDispatchServer<unknown>[] = [];
afterEach(() => {
  for (const server of servers.splice(0)) server.stop();
});

async function run(
  outcome: ForceStartResponse | { status: number; code: string; error: string },
  recover = false
) {
  const calls: { method: string; path: string; key: string | null; body: string }[] = [];
  const server = startFakeDispatch({
    handler: (call) => {
      calls.push({
        method: call.method,
        path: call.url.pathname,
        key: call.headers.get(IDEMPOTENCY_KEY_HEADER),
        body: call.body,
      });
      if ("status" in outcome)
        return Response.json(
          { code: outcome.code, error: outcome.error },
          { status: outcome.status }
        );
      return Response.json(
        recover ? { request, result: outcome.state === "pending" ? null : outcome } : outcome,
        {
          status: recover ? 200 : 201,
          headers: recover
            ? {}
            : { [IDEMPOTENCY_KEY_HEADER]: call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "" },
        }
      );
    },
  });
  servers.push(server);
  const dir = makeDirectory();
  let stdout = "";
  const code = await runDispatchCli(
    ["force-start", "--issue", "CORE-1", ...(recover ? ["--request", ID] : [])],
    {
      HOME: dir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "force-start-test",
      DISPATCH_URL: server.url,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_STATE_DIR: dir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: () => {},
      readText: (path) => readFileSync(path, "utf8"),
      cwd: dir,
    }
  );
  return { code, stdout, calls };
}

for (const outcome of outcomes) {
  for (const recover of [false, true]) {
    test(`${recover ? "recovery" : "create"} prints ${outcome.state} and exits ${outcome.state === "started" ? 0 : 1}`, async () => {
      const { code, stdout, calls } = await run(outcome, recover);
      expect(code).toBe(outcome.state === "started" ? 0 : 1);
      expect(stdout).toContain(`Force start CORE-1: ${outcome.state}`);
      expect(stdout).toContain(`Request: ${ID}`);
      expect(calls).toHaveLength(1);
      expect(calls[0]).toMatchObject({
        method: recover ? "GET" : "POST",
        path: recover ? `${PATH}/${ID}` : PATH,
      });
      if (!recover) {
        expect(calls[0]?.key).toBeTruthy();
        expect(JSON.parse(calls[0]?.body ?? "")).toEqual({});
      }
      if (outcome.state === "refused")
        expect(stdout).toContain(`${outcome.code}: ${outcome.message}`);
      if (outcome.state === "pending") {
        expect(stdout).toContain("No outcome is known.");
        expect(stdout).toContain(`dispatch force-start --issue CORE-1 --request ${ID}`);
        expect(stdout).not.toContain(": started");
        expect(stdout).not.toContain(": refused");
      }
    });
  }
}

function execute(
  fetchImpl: typeof fetch,
  extra: { signal?: AbortSignal; args?: Record<string, unknown> } = {}
) {
  return executeDispatchTool({
    tool: "dispatch_force_start",
    args: extra.args ?? { issue: "CORE-1" },
    cwd: "/workspace",
    host: "omp",
    sessionId: "force-start-test",
    config: { url: "http://dispatch.test", credential: bearerCredential(fixtureSecret("dsp")) },
    env: {},
    exec: async () => {
      throw new Error("no subprocess expected");
    },
    fetchImpl,
    signal: extra.signal,
  });
}

for (const outcome of outcomes) {
  test(`the command exposes only declared ${outcome.state} create fields from a newer server`, async () => {
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        Response.json(
          {
            ...outcome,
            outcome: "invented",
            ...(outcome.state === "pending"
              ? { generation: 99, code: "INVENTED", message: "Not a decision." }
              : {}),
          },
          {
            status: 201,
            headers: { [IDEMPOTENCY_KEY_HEADER]: call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "" },
          }
        ),
    });
    const result = await execute(dispatch.fetchImpl);
    expect(result.details).toEqual(outcome);
    expect(result.refused).toBe(outcome.state !== "started");
  });

  test(`a ${outcome.state} create retains its audience without changing its outcome`, async () => {
    for (const known of [true, false]) {
      const recipients = { known, items: [], event_ids: [] };
      const dispatch = fakeDispatchFetch({
        handler: (call) =>
          Response.json(
            { ...outcome, write_recipients: recipients },
            {
              status: 201,
              headers: {
                [IDEMPOTENCY_KEY_HEADER]: call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "",
              },
            }
          ),
      });
      const result = await execute(dispatch.fetchImpl);
      expect(result.details).toEqual({ ...outcome, write_recipients: recipients });
      expect(result.refused).toBe(outcome.state !== "started");
      expect(result.text).toContain(`Force start CORE-1: ${outcome.state}`);
      expect(result.text).toContain(known ? "Recipients: nobody." : "Recipients: unknown");
    }
  });

  test(`recovery preserves the request and act while normalizing its ${outcome.state} result`, async () => {
    const authorized: ForceStartRequest = {
      ...request,
      actor: {
        kind: "user",
        id: "operator@example.com",
        proven: true,
        act: {
          session: "operator-session",
          session_proven: true,
          token_id: ID,
          token_name: "Force start operator",
          scopes: ["person", "approve", "p0"],
        },
      },
    };
    const dispatch = fakeDispatchFetch({
      handler: () =>
        Response.json({
          request: authorized,
          result: outcome.state === "pending" ? null : { ...outcome, outcome: "invented" },
          outcome: "started",
          generation: 99,
        }),
    });
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureSecret("dsp")),
      dispatch.fetchImpl
    );
    expect(await client.forceStartRequest("CORE-1", ID)).toEqual({
      request: authorized,
      result: outcome.state === "pending" ? null : outcome,
    });
    const result = await execute(dispatch.fetchImpl, { args: { issue: "CORE-1", request: ID } });
    expect(result.details).toEqual(outcome);
    expect(result.refused).toBe(outcome.state !== "started");
  });
}

test("an interrupted create stays unsettled and prints its original retry key", async () => {
  const stopped = new AbortController();
  const dispatch = fakeDispatchFetch({
    handler: () => {
      stopped.abort(new Error("connection lost"));
      throw new TypeError("connection reset");
    },
  });
  const result = await execute(dispatch.fetchImpl, {
    signal: stopped.signal,
    args: { issue: "CORE-1", key: ID },
  });
  expect(result.refused).toBe(true);
  expect(result.text).toContain("Force start CORE-1: unsettled");
  expect(result.text).toContain(`Idempotency-Key: ${ID}`);
  expect(result.text).toContain(`dispatch force-start --issue CORE-1 --key ${ID}`);
  expect(result.text).not.toContain(": started");
  expect(result.text).not.toContain(": refused");
  expect(dispatch.calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER)).toBe(ID);
});

test("an unreadable create result remains unsettled with its original retry key", async () => {
  const dispatch = fakeDispatchFetch({
    handler: (call) =>
      Response.json(
        {},
        {
          status: 201,
          headers: { [IDEMPOTENCY_KEY_HEADER]: call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "" },
        }
      ),
  });
  const result = await execute(dispatch.fetchImpl);
  const key = dispatch.calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER);
  expect(result.refused).toBe(true);
  expect(result.text).toContain("Force start CORE-1: unsettled");
  expect(result.text).toContain(`Idempotency-Key: ${key}`);
  expect(result.text).toContain(`dispatch force-start --issue CORE-1 --key ${key}`);
});

for (const [status, code] of [
  [401, "UNAUTHORIZED"],
  [403, "OAUTH_SCOPE_REQUIRED"],
  [403, "READ_ONLY_TOKEN"],
  [404, "LEGION_NOT_CONFIGURED"],
] as const) {
  test(`${code} exits 1 without reporting a request or a start`, async () => {
    const result = await run({ status, code, error: "Force start is unavailable to this caller." });
    expect(result.code).toBe(1);
    expect(result.stdout).toContain(code);
    expect(result.stdout).not.toContain("Request:");
    expect(result.stdout).not.toContain(": started");
    expect(result.calls).toHaveLength(1);
  });
}

test("the command waits through the server window without an early silence retry or deadline", async () => {
  jest.useFakeTimers();
  const answer = Promise.withResolvers<Response>();
  const dispatch = fakeDispatchFetch({ handler: () => answer.promise });
  try {
    const pending = execute(dispatch.fetchImpl);
    await turnsUntil("Force start request", () => dispatch.calls.length > 0);
    jest.advanceTimersByTime(FORCE_START_REQUEST_WINDOW_MS + 1);
    expect(dispatch.calls).toHaveLength(1);
    expect(dispatch.calls[0]?.signal?.aborted).toBe(false);
    answer.resolve(
      Response.json(outcomes[0], {
        status: 201,
        headers: {
          [IDEMPOTENCY_KEY_HEADER]: dispatch.calls[0]?.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "",
        },
      })
    );
    expect((await pending).text).toContain(": started");
  } finally {
    jest.useRealTimers();
  }
});

test("AskGate reviews the create and keyed retry, but not the request recovery read", () => {
  expect(gatedWrite("dispatch_force_start", { issue: "CORE-1" }, "/workspace")).toBe(true);
  expect(gatedWrite("dispatch_force_start", { issue: "CORE-1", key: ID }, "/workspace")).toBe(true);
  expect(gatedWrite("dispatch_force_start", { issue: "CORE-1", request: ID }, "/workspace")).toBe(
    false
  );
});
