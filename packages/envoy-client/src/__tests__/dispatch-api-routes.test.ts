import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { bearerCredential } from "../bearer";
import { WRITE_ROUTES, writeRoute } from "../dispatch-commands/api";
import { DispatchClient } from "../dispatch-http";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

const NO_COMMAND: Readonly<Partial<Record<ClientMethod, string>>> = {
  deliveryReply: "the plugins' answer to a delivery they took (src/delivery.ts)",
  acceptCommentDelivery:
    "the plugins' take of a person's direct post as their user's turn (pi-shared's accept-user-turn.ts)",
  reportUnsubscribeRequest:
    "the plugins' report that a session follows a topic no longer (src/host/removals.ts)",
  reportHeldMessages:
    "the plugins' report of the messages their session holds (src/host/held-messages.ts)",
  reportWorkflowRun: "the Legion phase tool reports a task's bound launch, not a handoff CLI write",
  writePersonWait: "the Legion architect declares a wait or acknowledges its wake with its session",
  sendRoute: "dispatch api's write of the route its caller names (src/dispatch-commands/api.ts)",
  recordCheckInReminder:
    "pi-envoy's check-in timer (pi-shared's check-in-timer.ts) records each reminder; no command does",
};

const UNSENT_V1_PROJECT_WRITES = [
  ["/api/v1/projects", "/api/v1/projects", "project"],
  ["/api/v1/projects/CORE/related", "/api/v1/projects/{key}/related", "related"],
  [
    "/api/v1/projects/CORE/architecture-sources/sync",
    "/api/v1/projects/{key}/architecture-sources/sync",
    "architecture-sync",
  ],
  [
    "/api/v1/projects/CORE/architecture-source/sync",
    "/api/v1/projects/{key}/architecture-source/sync",
    "architecture-sync",
  ],
  [
    "/api/v1/projects/CORE/architecture-sources/acme/repo/sync",
    "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
    "architecture-sync",
  ],
] as const;

const OLDER_FORMS: ReadonlySet<string> = new Set([
  "POST /api/v1/artifacts/{id}/asks",
  "POST /api/v1/artifacts/{id}/comments",
  "POST /api/v1/agents/{session}/artifacts",
  "PATCH /api/v1/artifacts/{id}",
  "POST /api/v1/artifacts/{id}/edits",
  "POST /api/v1/artifacts/{id}/approval-requests",
  "POST /api/v1/artifacts/{id}/plan-reviews",
  "POST /api/v1/artifacts/{id}/versions/{number}/reviews",
  "POST /api/v1/issues/{key}/artifacts",
  "POST /api/v1/projects/{key}/artifacts",
  "DELETE /api/v1/artifacts/{id}",
  "POST /api/v1/artifacts/{id}/restores",
  "POST /api/v1/markdown/round-trip",
  "POST /api/v1/markdown/file-round-trip",
  "POST /api/v1/issues/{key}/messages",
  "POST /api/v2/issues/{key}/messages",
  "POST /api/v1/agents/{session}/messages",
  "POST /api/v2/agents/{session}/messages",
  "POST /api/v1/messages/{id}/reply",
  "PATCH /api/v1/messages/{id}",
  "PATCH /api/v2/messages/{id}",
  "DELETE /api/v1/messages/{id}",
  "DELETE /api/v2/messages/{id}",
]);

const SUCCEEDED_ON_V2: Readonly<Record<string, string>> = {
  "POST /api/v1/issues": "POST /api/v2/issues",
  "PATCH /api/v1/issues/{key}": "PATCH /api/v2/issues/{key}",
  "POST /api/v1/issues/{key}/status-change": "PATCH /api/v2/issues/{key}",
  "POST /api/v1/issues/{key}/claim": "PUT /api/v2/issues/{key}/claim",
  "DELETE /api/v1/issues/{key}/claim": "DELETE /api/v2/issues/{key}/claim",
  "POST /api/v1/issues/{key}/asks": "POST /api/v2/issues/{key}/asks",
  "PATCH /api/v1/asks/{id}": "PATCH /api/v2/asks/{id}",
  "POST /api/v1/asks/{id}/resolve": "PUT /api/v2/asks/{id}/state",
  "POST /api/v1/asks/{id}/answer": "PUT /api/v2/asks/{id}/state",
  "PUT /api/v1/asks/{id}/followers/{session}": "PUT /api/v2/asks/{id}/followers/{session}",
  "DELETE /api/v1/asks/{id}/followers/{session}": "DELETE /api/v2/asks/{id}/followers/{session}",
  "POST /api/v1/issues/{key}/comments": "POST /api/v2/issues/{key}/comments",
  "POST /api/v1/comments/{id}/resolve": "PUT /api/v2/comments/{id}/state",
  "POST /api/v1/comments/{id}/reopen": "PUT /api/v2/comments/{id}/state",
  "POST /api/v1/comments/{id}/accept": "PUT /api/v2/comments/{id}/state",
  "POST /api/v1/comments/{id}/reject": "PUT /api/v2/comments/{id}/state",
  "PATCH /api/v1/comments/{id}": "PATCH /api/v2/comments/{id}",
  "DELETE /api/v1/comments/{id}": "DELETE /api/v2/comments/{id}",
  "PUT /api/v1/comments/{id}/followers/{session}": "PUT /api/v2/comments/{id}/followers/{session}",
  "DELETE /api/v1/comments/{id}/followers/{session}":
    "DELETE /api/v2/comments/{id}/followers/{session}",
  "POST /api/v1/delivery-rank": "POST /api/v2/delivery-rank",
  "POST /api/v1/projects/{key}/delivery-rank": "POST /api/v2/projects/{key}/delivery-rank",
  "POST /api/v1/projects/{key}/results": "POST /api/v2/projects/{key}/spec-check-results",
};

// If this test fails because it is brittle, delete it.
test("every write DispatchClient sends has a row in dispatch api's table", async () => {
  const methods = clientMethodNames();
  expect(methods.sort()).toEqual(Object.keys(CALLS).sort());

  const rowless: string[] = [];
  const reached = new Set<string>();
  for (const name of methods as ClientMethod[]) {
    const writes: { readonly method: string; readonly path: string }[] = [];
    const recording = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(String(input));
      const method = init?.method ?? "GET";
      if (method === "GET") return Response.json({});
      writes.push({ method, path: pathname });
      return Response.json({});
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureSecret("dsp")),
      recording,
      { sleep: async () => {} }
    );
    await CALLS[name](client).catch(() => undefined);

    if (NO_COMMAND[name] !== undefined) {
      expect({ name, writes: writes.length > 0 }).toEqual({ name, writes: true });
      continue;
    }
    for (const write of writes) {
      const row = writeRoute(write.method, write.path);
      if (row === undefined) rowless.push(`${name}: ${write.method} ${write.path}`);
      else reached.add(`${row.method} ${row.pattern}`);
    }
  }
  expect(rowless).toEqual([]);
  for (const [old, successor] of Object.entries(SUCCEEDED_ON_V2)) {
    expect({ old, sent: reached.has(old), successorSent: reached.has(successor) }).toEqual({
      old,
      sent: false,
      successorSent: true,
    });
  }
  const unsent = UNSENT_V1_PROJECT_WRITES.map(([, pattern]) => `POST ${pattern}`);
  expect([...reached, ...unsent, ...Object.keys(SUCCEEDED_ON_V2)].sort()).toEqual(
    WRITE_ROUTES.filter((row) => !row.commands.includes("config"))
      .map((row) => `${row.method} ${row.pattern}`)
      .filter((row) => !OLDER_FORMS.has(row))
      .sort()
  );
});

test("no method of DispatchClient calls a message route", async () => {
  const called: string[] = [];
  for (const [name, call] of Object.entries(CALLS)) {
    const recording = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(String(input));
      if (/\/(?:messages|message-threads)(?:\/|$)/.test(pathname)) {
        called.push(`${name}: ${init?.method ?? "GET"} ${pathname}`);
      }
      return Response.json({});
    }) as typeof fetch;
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureSecret("dsp")),
      recording,
      { sleep: async () => {} }
    );
    await call(client).catch(() => undefined);
  }
  expect(called).toEqual([]);
});

test("a change of an ask's state offers both commands that make one", () => {
  expect(writeRoute("PUT", "/api/v2/asks/ask-1/state")?.commands).toEqual([
    "answer",
    "resolve-ask",
  ]);
});

test("a write of a document names one command under /api/v1 and /api/v2", () => {
  for (const [method, old, moved] of [
    ["POST", "/api/v1/artifacts/doc-1/asks", "/api/v2/artifacts/doc-1/asks"],
    ["POST", "/api/v1/artifacts/doc-1/comments", "/api/v2/artifacts/doc-1/comments"],
    ["POST", "/api/v1/agents/ses-1/artifacts", "/api/v2/agents/ses-1/artifacts"],
    ["PATCH", "/api/v1/artifacts/doc-1", "/api/v2/artifacts/doc-1"],
    ["POST", "/api/v1/artifacts/doc-1/edits", "/api/v2/artifacts/doc-1/edits"],
    [
      "POST",
      "/api/v1/artifacts/doc-1/approval-requests",
      "/api/v2/artifacts/doc-1/approval-requests",
    ],
    ["POST", "/api/v1/artifacts/doc-1/plan-reviews", "/api/v2/artifacts/doc-1/plan-reviews"],
    ["POST", "/api/v1/artifacts/doc-1/versions/2/reviews", "/api/v2/artifacts/doc-1/reviews"],
    ["POST", "/api/v1/issues/CORE-1/artifacts", "/api/v2/issues/CORE-1/artifacts"],
    ["POST", "/api/v1/projects/CORE/artifacts", "/api/v2/projects/CORE/artifacts"],
    ["DELETE", "/api/v1/artifacts/doc-1", "/api/v2/artifacts/doc-1"],
    ["POST", "/api/v1/artifacts/doc-1/restores", "/api/v2/artifacts/doc-1/restores"],
    ["POST", "/api/v1/markdown/round-trip", "/api/v2/markdown-round-trips"],
    ["POST", "/api/v1/markdown/file-round-trip", "/api/v2/markdown-file-round-trips"],
  ] as const) {
    const commands = writeRoute(method, old)?.commands;
    expect(commands).toBeDefined();
    expect(writeRoute(method, moved)?.commands).toEqual(commands);
  }
});

test("the shared conversation write route offers both authoring commands", () => {
  expect(writeRoute("POST", "/api/v2/issues/CORE-1/node-operations")?.commands).toEqual([
    "requirement",
    "check",
  ]);
});

test.each([
  ["POST", "/issues", ["issue"]],
  ["PATCH", "/issues/CORE-1", ["issue-update", "issue blocker add", "issue blocker remove"]],
  ["POST", "/issues/CORE-1/status-change", ["issue-update"]],
  ["POST", "/issues/CORE-1/claim", ["claim"]],
  ["DELETE", "/issues/CORE-1/claim", ["claim"]],
])("%s /api/v1%s names the command that makes the write", (method, path, commands) => {
  expect(writeRoute(method, `/api/v1${path}`)?.commands).toEqual(commands);
});

test.each(UNSENT_V1_PROJECT_WRITES)(
  "the old project write %s still names its command",
  (path, pattern, command) => {
    expect(writeRoute("POST", path)).toEqual({ method: "POST", pattern, commands: [command] });
  }
);

test("a comment write at its old address names the command that sends it at /api/v2", () => {
  for (const [method, path, commands] of [
    ["POST", "/api/v1/issues/CORE-1/comments", ["comment", "suggest"]],
    ["PATCH", "/api/v1/comments/c-1", ["edit-comment"]],
    ["DELETE", "/api/v1/comments/c-1", ["delete-comment"]],
    ["POST", "/api/v1/comments/c-1/resolve", ["resolve-comment"]],
    ["POST", "/api/v1/comments/c-1/reopen", ["reopen-comment"]],
    ["POST", "/api/v1/comments/c-1/accept", ["accept-suggestion"]],
    ["POST", "/api/v1/comments/c-1/reject", ["reject-suggestion"]],
    ["PUT", "/api/v1/comments/c-1/followers/ses-1", ["follow"]],
    ["DELETE", "/api/v1/comments/c-1/followers/ses-1", ["unfollow"]],
  ] as const) {
    const named = writeRoute(method, path)?.commands;
    expect({ method, path, commands: named }).toEqual({ method, path, commands: [...commands] });
  }
});

test("a write at a message's address names the command of comments that does it", () => {
  for (const [method, path, commands] of [
    ["POST", "/api/v1/issues/CORE-1/messages", ["comment"]],
    ["POST", "/api/v2/agents/session-1/messages", ["comment"]],
    ["PATCH", "/api/v1/messages/m-1", ["edit-comment"]],
    ["DELETE", "/api/v2/messages/m-1", ["delete-comment"]],
  ] as const) {
    const named = writeRoute(method, path)?.commands;
    expect({ method, path, commands: named }).toEqual({ method, path, commands: [...commands] });
  }
});

test("settings write routes name dispatch config", () => {
  expect(writeRoute("PUT", "/api/v2/projects/CORE/legion/daemon")?.commands).toContain("config");
  expect(writeRoute("DELETE", "/api/v2/projects/CORE/legion/daemon")?.commands).toContain("config");
  expect(writeRoute("PATCH", "/api/v2/projects/CORE")?.commands).toContain("config");
  expect(writeRoute("PUT", "/api/v2/projects/CORE/spec-sources/acme/repo")?.commands).toContain(
    "config"
  );
});

test("config writes are rows in the shared route table", () => {
  const rows = [
    ["PUT", "/api/v2/projects/CORE/legion/daemon", "/api/v2/projects/{key}/legion/daemon"],
    ["DELETE", "/api/v2/projects/CORE/legion/daemon", "/api/v2/projects/{key}/legion/daemon"],
    ["PUT", "/api/v1/projects/CORE/legion/daemon", "/api/v1/projects/{key}/legion/daemon"],
    ["DELETE", "/api/v1/projects/CORE/legion/daemon", "/api/v1/projects/{key}/legion/daemon"],
    [
      "PUT",
      "/api/v1/projects/CORE/default-repository",
      "/api/v1/projects/{key}/default-repository",
    ],
    ["PUT", "/api/v1/projects/CORE/default-assignee", "/api/v1/projects/{key}/default-assignee"],
    ["PUT", "/api/v1/projects/CORE/proven-sessions", "/api/v1/projects/{key}/proven-sessions"],
    ["DELETE", "/api/v1/projects/CORE/proven-sessions", "/api/v1/projects/{key}/proven-sessions"],
    [
      "PUT",
      "/api/v1/projects/CORE/architecture-sources/acme/repo",
      "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
    ],
    [
      "DELETE",
      "/api/v1/projects/CORE/architecture-sources/acme/repo",
      "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
    ],
    [
      "PUT",
      "/api/v2/projects/CORE/architecture-sources/acme/repo",
      "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    ],
    [
      "DELETE",
      "/api/v2/projects/CORE/architecture-sources/acme/repo",
      "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    ],
    [
      "PUT",
      "/api/v1/projects/CORE/spec-sources/acme/repo",
      "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
    ],
    [
      "DELETE",
      "/api/v1/projects/CORE/spec-sources/acme/repo",
      "/api/v1/projects/{key}/spec-sources/{owner}/{repo}",
    ],
    [
      "PUT",
      "/api/v2/projects/CORE/spec-sources/acme/repo",
      "/api/v2/projects/{key}/spec-sources/{owner}/{repo}",
    ],
    [
      "DELETE",
      "/api/v2/projects/CORE/spec-sources/acme/repo",
      "/api/v2/projects/{key}/spec-sources/{owner}/{repo}",
    ],
    ["PUT", "/api/v2/settings/new-issue", "/api/v2/settings/new-issue"],
    ["DELETE", "/api/v2/settings/new-issue", "/api/v2/settings/new-issue"],
  ] as const;
  for (const [method, path, pattern] of rows) {
    const row = { method, pattern, commands: ["config"] };
    expect(WRITE_ROUTES).toContainEqual(row);
    expect(writeRoute(method, path)).toEqual(row);
  }
  expect(writeRoute("PATCH", "/api/v2/projects/CORE")).toEqual({
    method: "PATCH",
    pattern: "/api/v2/projects/{key}",
    commands: ["config"],
    fieldsNoCommandWrites: ["gated_steps"],
  });
  expect(writeRoute("PUT", "/api/v1/projects/CORE/gated-steps")).toBeUndefined();
  expect(writeRoute("PUT", "/api/v2/projects/CORE/gated-steps")).toBeUndefined();
  expect(writeRoute("PUT", "/api/v2/projects/CORE/delivery-rank-order")).toBeUndefined();
});
