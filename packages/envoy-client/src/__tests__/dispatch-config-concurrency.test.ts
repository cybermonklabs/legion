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
  expect(started).toBe(8);
  expect(paths.sort()).toEqual([
    "/api/v1/projects",
    "/api/v1/projects/CORE/architecture-sources",
    "/api/v1/projects/CORE/legion/daemon",
    "/api/v1/projects/CORE/spec-sources",
    "/api/v1/settings/delivery",
    "/api/v1/settings/direct-post-form",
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
    "direct-post-form",
    "delivery",
  ]);
  expect(rows.find((row) => row.setting === "architecture-sources")?.error).toBe("probe refused");
  expect(rows.find((row) => row.setting === "delivery")?.value).toBe("/api/v1/settings/delivery");
});
