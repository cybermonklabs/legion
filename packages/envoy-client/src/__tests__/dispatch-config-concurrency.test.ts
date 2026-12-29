import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { bearerCredential } from "../bearer";
import { configCommand } from "../dispatch-commands/config";
import type { CommandContext } from "../dispatch-commands/context";
import { DispatchClient, DispatchWriteUnsettledError, writeOutcomeUnknown } from "../dispatch-http";
import { messageFor } from "../errors";

test("config list reads each real path once concurrently and preserves order and refusals", async () => {
  const { promise: gate, resolve: release } = Promise.withResolvers<void>();
  const paths: string[] = [];
  const client = {
    async readRoute(path: string) {
      paths.push(path);
      await gate;
      if (path === "/api/v1/projects/CORE/architecture-sources") throw new Error("probe refused");
      if (path === "/api/v1/projects")
        return { status: 200, payload: [{ key: "CORE", gated_steps: [], proven_sessions: false }] };
      if (path === "/api/v1/settings/project-default-assignees")
        return { status: 200, payload: [{ project: "CORE", assignee: "alice" }] };
      return { status: 200, payload: path };
    },
  };
  const pending = configCommand({
    args: { action: "list", project: "CORE" },
    client,
  } as unknown as CommandContext);
  const started = paths.length;
  release();
  const result = await pending;
  const rows = JSON.parse(result.text) as { setting: string; value?: unknown; error?: string }[];
  expect(started).toBe(7);
  expect(paths.sort()).toEqual([
    "/api/v1/projects",
    "/api/v1/projects/CORE/architecture-sources",
    "/api/v1/projects/CORE/legion/daemon",
    "/api/v1/projects/CORE/spec-sources",
    "/api/v1/settings/delivery",
    "/api/v1/settings/new-issue",
    "/api/v1/settings/project-default-assignees",
  ]);
  expect(rows.map((row) => row.setting)).toEqual([
    "legion-daemon",
    "default-repository",
    "default-assignee",
    "gated-steps",
    "proven-sessions",
    "architecture-sources",
    "spec-sources",
    "new-issue",
    "delivery",
  ]);
  expect(rows.find((row) => row.setting === "architecture-sources")?.error).toBe("probe refused");
  expect(rows.find((row) => row.setting === "delivery")?.value).toBe("/api/v1/settings/delivery");
});

test.each(["plain", "control characters"] as const)(
  "a config write keeps a safe ordinary 429 diagnostic with %s",
  async (kind) => {
    const token = fixtureSecret("config");
    const code = kind === "plain" ? "UPSTREAM_QUOTA" : `QUOTA_\u001b[31m\u202e_${token}`;
    const requests: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        requests.push(`${request.method} ${new URL(request.url).pathname}`);
        return Response.json({ code }, { status: 429 });
      },
    });
    try {
      const client = new DispatchClient(server.url.origin, bearerCredential(token));
      const error = await configCommand({
        client,
        actor: { kind: "session", id: "ses_fixture" },
        args: { action: "set", project: "CORE", setting: "default-repository", value: "acme/repo" },
      } as unknown as CommandContext).catch((caught: unknown) => caught);

      expect(requests).toEqual(["PUT /api/v1/projects/CORE/default-repository"]);
      const safeCode = kind === "plain" ? "UPSTREAM_QUOTA" : "HTTP_429";
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ attempts: 1, last: { status: 429, code: safeCode } });
      expect(writeOutcomeUnknown(error)).toBe(true);
      const diagnostic = messageFor(error);
      expect(diagnostic).not.toContain("\u001b");
      expect(diagnostic).not.toContain("\u202e");
      expect(diagnostic).not.toContain(token);
      expect(diagnostic).toStartWith(`HTTP 429 ${safeCode}:`);
      if (kind === "plain") expect(diagnostic).not.toContain("HTTP_429");
      expect(diagnostic).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    } finally {
      server.stop(true);
    }
  }
);
