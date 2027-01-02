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
      if (path === "/api/v2/projects/CORE?include=sources") throw new Error("probe refused");
      if (path.startsWith("/api/v2/projects?")) {
        const items = [
          { key: "CORE", gated_steps: [], proven_sessions: false, default_assignee: "alice" },
        ];
        return { status: 200, payload: { items, total: 1, limit: 200, offset: 0 } };
      }
      if (path === "/api/v2/projects/CORE?include=daemon")
        return { status: 200, payload: { key: "CORE", daemon: { state_url: "https://state" } } };
      if (path === "/api/v2/settings")
        return { status: 200, payload: { new_issue: { label: "intake", session: "" } } };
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
  expect(started).toBe(5);
  expect(paths.sort()).toEqual([
    "/api/v2/projects/CORE?include=daemon",
    "/api/v2/projects/CORE?include=sources",
    "/api/v2/projects?include=default_assignee&limit=200&offset=0",
    "/api/v2/projects?limit=200&offset=0",
    "/api/v2/settings",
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
  ]);
  for (const setting of ["architecture-sources", "spec-sources"])
    expect(rows.find((row) => row.setting === setting)?.error, setting).toBe("probe refused");
  expect(rows.find((row) => row.setting === "legion-daemon")?.value).toEqual({
    project: "CORE",
    state_url: "https://state",
  });
  expect(rows.find((row) => row.setting === "new-issue")?.value).toEqual({
    label: "intake",
    session: "",
  });
});

function shrinkingProjects() {
  const others = Array.from({ length: 200 }, (_, at) => ({ key: `OTHER${at}` }));
  const all = [...others, { key: "CORE", default_repository: "acme/last", gated_steps: ["spec"] }];
  const offsets: Record<string, number[]> = {};
  const client = {
    async readRoute(path: string) {
      const { pathname, searchParams } = new URL(path, "http://dispatch.test");
      if (pathname !== "/api/v2/projects") return { status: 200, payload: path };
      const offset = Number(searchParams.get("offset"));
      const limit = Number(searchParams.get("limit"));
      const include = searchParams.get("include") ?? "";
      const asked = offsets[include] ?? [];
      offsets[include] = asked;
      const rows = asked.length === 0 ? all : all.slice(1);
      asked.push(offset);
      return {
        status: 200,
        payload: { items: rows.slice(offset, offset + limit), total: rows.length, limit, offset },
      };
    },
  };
  return { client, offsets };
}

test("config get reads the projects again when one leaves between two pages", async () => {
  const { client, offsets } = shrinkingProjects();
  const result = await configCommand({
    args: { action: "get", setting: "default-repository", project: "CORE" },
    client,
  } as unknown as CommandContext);
  expect(JSON.parse(result.text)).toBe("acme/last");
  expect(offsets).toEqual({ "": [0, 199, 0, 199] });
});

test("config list shares one whole reading of the projects between their settings", async () => {
  const { client, offsets } = shrinkingProjects();
  const result = await configCommand({
    args: { action: "list", project: "CORE" },
    client,
  } as unknown as CommandContext);
  const rows = JSON.parse(result.text) as { setting: string; value?: unknown; error?: string }[];
  const read = (setting: string) => rows.find((row) => row.setting === setting);
  expect(read("default-repository")).toMatchObject({ value: "acme/last" });
  expect(read("gated-steps")).toMatchObject({ value: ["spec"] });
  expect(offsets).toEqual({ "": [0, 199, 0, 199], default_assignee: [0, 199, 0, 199] });
});
