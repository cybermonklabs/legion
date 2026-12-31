import { expect, test } from "bun:test";
import { configCommand } from "../dispatch-commands/config";
import type { CommandContext } from "../dispatch-commands/context";

test("config list reads each real path once concurrently and preserves order and refusals", async () => {
  const { promise: gate, resolve: release } = Promise.withResolvers<void>();
  const paths: string[] = [];
  const client = {
    async readRoute(path: string) {
      paths.push(path);
      await gate;
      if (path.startsWith("/api/v2/projects/CORE/architecture-sources"))
        throw new Error("probe refused");
      if (path.startsWith("/api/v2/projects?")) {
        const items = [
          { key: "CORE", gated_steps: [], proven_sessions: false, default_assignee: "alice" },
        ];
        return { status: 200, payload: { items, total: 1, limit: 200, offset: 0 } };
      }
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
    "/api/v1/projects/CORE/spec-sources",
    "/api/v2/projects/CORE/architecture-sources?limit=200&offset=0",
    "/api/v2/projects/CORE/legion/daemon",
    "/api/v2/projects?include=default_assignee&limit=200&offset=0",
    "/api/v2/projects?limit=200&offset=0",
    "/api/v2/settings/delivery",
    "/api/v2/settings/new-issue",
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
  expect(rows.find((row) => row.setting === "delivery")?.value).toBe("/api/v2/settings/delivery");
});
