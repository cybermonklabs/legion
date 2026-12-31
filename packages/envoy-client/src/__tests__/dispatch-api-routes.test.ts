import { expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { bearerCredential } from "../bearer";
import { WRITE_ROUTES, writeRoute } from "../dispatch-commands/api";
import { DispatchClient } from "../dispatch-http";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

const NO_COMMAND: Readonly<Partial<Record<ClientMethod, string>>> = {
  deliveryReply: "the plugins' answer to a delivery they took (src/delivery.ts)",
  acceptMessageDelivery:
    "Oh My Pi's acceptance of a person's direct message as its user's turn (pi-shared's accept-user-turn.ts)",
  acceptCommentDelivery:
    "the plugins' take of a person's direct post as their user's turn (pi-shared's accept-user-turn.ts)",
  nameArtifactVersion: "no caller outside DispatchClient's own tests",
  reportWorkflowRun: "the Legion phase tool reports a task's bound launch, not a handoff CLI write",
  writePersonWait: "the Legion architect declares a wait or acknowledges its wake with its session",
  sendRoute: "dispatch api's write of the route its caller names (src/dispatch-commands/api.ts)",
};

const SOURCES_SYNC = "/api/v1/projects/DSP/architecture-sources/sync";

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
      if (method === "POST" && pathname === SOURCES_SYNC) {
        return Response.json(
          {
            code: "NOT_FOUND",
            error: `${NO_ROUTE_MESSAGE_PREFIX}POST ${SOURCES_SYNC}`,
            hint: "GET /api/v1 lists every route",
          },
          { status: 404 }
        );
      }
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
  expect([...reached].sort()).toEqual(
    WRITE_ROUTES.filter((row) => !row.commands.includes("config"))
      .map((row) => `${row.method} ${row.pattern}`)
      .sort()
  );
});

test("the shared conversation write route offers both authoring commands", () => {
  expect(writeRoute("POST", "/api/v2/issues/CORE-1/node-operations")?.commands).toEqual([
    "requirement",
    "check",
  ]);
});

test("a comment write at its old address names the command that sends it at /api/v2", () => {
  for (const [method, path, commands] of [
    ["POST", "/api/v1/issues/CORE-1/comments", ["comment", "suggest"]],
    ["PATCH", "/api/v1/comments/c-1", ["edit-comment"]],
    ["DELETE", "/api/v1/comments/c-1", ["delete-comment"]],
    ["POST", "/api/v1/comments/c-1/resolve", ["resolve-comment"]],
    ["POST", "/api/v1/comments/c-1/reopen", ["reopen-comment"]],
    ["POST", "/api/v1/comments/c-1/accept", ["accept-suggestion"]],
    ["POST", "/api/v1/comments/c-1/reject", ["reject-suggestion"]],
  ] as const) {
    const named = writeRoute(method, path)?.commands;
    expect({ method, path, commands: named }).toEqual({ method, path, commands: [...commands] });
  }
});

test("settings write routes name dispatch config", () => {
  expect(writeRoute("PUT", "/api/v2/projects/CORE/legion/daemon")?.commands).toContain("config");
  expect(writeRoute("DELETE", "/api/v2/projects/CORE/legion/daemon")?.commands).toContain("config");
  expect(writeRoute("PATCH", "/api/v2/projects/CORE")?.commands).toContain("config");
  expect(writeRoute("PUT", "/api/v2/settings/delivery")?.commands).toContain("config");
  expect(writeRoute("PUT", "/api/v1/projects/CORE/spec-sources/acme/repo")?.commands).toContain(
    "config"
  );
  expect(writeRoute("DELETE", "/api/v2/settings/delivery")).toBeUndefined();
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
    ["PUT", "/api/v2/settings/new-issue", "/api/v2/settings/new-issue"],
    ["DELETE", "/api/v2/settings/new-issue", "/api/v2/settings/new-issue"],
    ["PUT", "/api/v2/settings/delivery", "/api/v2/settings/delivery"],
    ["PUT", "/api/v1/settings/new-issue", "/api/v1/settings/new-issue"],
    ["DELETE", "/api/v1/settings/new-issue", "/api/v1/settings/new-issue"],
    ["PUT", "/api/v1/settings/delivery", "/api/v1/settings/delivery"],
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
