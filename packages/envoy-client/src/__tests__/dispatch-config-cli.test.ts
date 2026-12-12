import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { join, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { selfOwner, writeAskgateRecord } from "../askgate-marker";

const entry = resolve(import.meta.dir, "../../bin/dispatch.ts");
const makeDirectory = temporaryDirectories("dispatch-config-cli");
const session = "config-cli-session";
let home: string;
let server: Bun.Server<undefined>;
let current: string | null;
let refusal: boolean;
let rejectReads: boolean;
let legionIssue: string | undefined;
let writeReply: "html" | "invalid-json" | "empty-200" | "json-202" | undefined;
let recipients: boolean;
let requests: { method: string; path: string; body: unknown }[];

beforeEach(() => {
  home = makeDirectory();
  current = null;
  refusal = false;
  rejectReads = false;
  legionIssue = undefined;
  writeReply = undefined;
  recipients = false;
  requests = [];
  server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      const text = await request.text();
      const body = text ? JSON.parse(text) : null;
      requests.push({ method: request.method, path, body });
      if (request.method === "GET" && rejectReads)
        return Response.json({ code: "UNAUTHORIZED", error: "invalid token" }, { status: 401 });
      if (path === "/api/v1/settings/project-default-assignees") {
        return Response.json(
          { code: "OAUTH_SCOPE_REQUIRED", error: "person scope required" },
          { status: 403 }
        );
      }
      if (path === "/api/v1/projects")
        return Response.json([{ key: "CORE", gated_steps: [], proven_sessions: false }]);
      if (
        path === "/api/v1/projects/CORE/architecture-sources" ||
        path === "/api/v1/projects/CORE/spec-sources"
      )
        return Response.json([]);
      if (path === "/api/v1/settings/delivery") return Response.json(null);
      if (path === "/api/v1/settings/new-issue") return Response.json({ label: "", session: "" });
      if (path !== "/api/v1/projects/CORE/legion/daemon") {
        return Response.json({ code: "NOT_FOUND", error: path }, { status: 404 });
      }
      if (request.method !== "GET" && body?.actor?.kind !== "session") {
        return Response.json(
          { code: "ACTOR_KIND", error: "bearer callers require actor.kind session" },
          { status: 400 }
        );
      }
      if (request.method !== "GET" && refusal) {
        return Response.json(
          {
            code: "PROJECT_SCOPE_DEPLOYMENT",
            error: "project-scoped credential cannot write deployment settings",
          },
          { status: 403 }
        );
      }
      if (request.method === "PUT" && writeReply === "html")
        return new Response("<html>sign in</html>", { headers: { "Content-Type": "text/html" } });
      if (request.method === "PUT" && writeReply === "invalid-json")
        return new Response("{", { headers: { "Content-Type": "application/json" } });
      if (request.method === "PUT" && writeReply === "empty-200")
        return new Response(null, { status: 200 });
      if (request.method === "DELETE" && writeReply === "empty-200")
        return new Response(null, { status: 200 });
      if (request.method === "PUT" && writeReply === "json-202")
        return Response.json({ accepted: true }, { status: 202 });
      if (recipients && request.method === "PUT") {
        current = body.state_url;
        return Response.json({
          project: "CORE",
          state_url: current,
          write_recipients: { known: true, items: [], event_ids: [] },
        });
      }
      if (recipients && request.method === "DELETE") {
        current = null;
        return Response.json({
          value: null,
          write_recipients: { known: true, items: [], event_ids: [] },
        });
      }
      if (request.method === "PUT") current = body.state_url;
      if (request.method === "DELETE") {
        current = null;
        return new Response(null, { status: 204 });
      }
      return Response.json(current === null ? null : { project: "CORE", state_url: current });
    },
  });
});
afterEach(() => server?.stop(true));

async function run(...args: string[]) {
  const child = Bun.spawn([process.execPath, entry, ...args], {
    cwd: home,
    env: {
      ...bunCacheOff,
      HOME: home,
      XDG_CONFIG_HOME: join(home, "config"),
      PATH: process.env.PATH ?? "",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: session,
      ...(legionIssue === undefined ? {} : { LEGION_ISSUE: legionIssue }),
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

describe("dispatch config through the CLI", () => {
  test("sets, reads and unsets a daemon with the acting session", async () => {
    const set = await run(
      "config",
      "set",
      "legion-daemon",
      "https://daemon.internal.example",
      "--project",
      "CORE"
    );
    expect(set.code).toBe(0);
    expect(requests[0]).toEqual({
      method: "PUT",
      path: "/api/v1/projects/CORE/legion/daemon",
      body: {
        state_url: "https://daemon.internal.example",
        actor: {
          kind: "session",
          id: session,
          origin: { cwd: home, host: "omp", machine: expect.any(String) },
        },
      },
    });
    const get = await run("config", "get", "legion-daemon", "--project", "CORE");
    expect(get.code).toBe(0);
    expect(get.stdout).toContain("https://daemon.internal.example");
    const unset = await run("config", "unset", "legion-daemon", "--project", "CORE");
    expect(unset.code).toBe(0);
    expect(requests[2]?.body).toEqual({
      actor: {
        kind: "session",
        id: session,
        origin: { cwd: home, host: "omp", machine: expect.any(String) },
      },
    });
    const after = await run("config", "get", "legion-daemon", "--project", "CORE");
    expect(after.code).toBe(0);
    expect(after.stdout).not.toContain("https://daemon.internal.example");
  });

  test("set and unset return JSON with write recipients", async () => {
    recipients = true;
    const set = await run(
      "config",
      "set",
      "legion-daemon",
      "https://daemon.internal.example",
      "--project",
      "CORE"
    );
    expect(set.code).toBe(0);
    expect(JSON.parse(set.stdout)).toEqual({
      project: "CORE",
      state_url: "https://daemon.internal.example",
      write_recipients: { known: true, items: [], event_ids: [] },
    });
    const unset = await run("config", "unset", "legion-daemon", "--project", "CORE");
    expect(unset.code).toBe(0);
    expect(JSON.parse(unset.stdout)).toEqual({
      value: null,
      write_recipients: { known: true, items: [], event_ids: [] },
    });
  });

  test("a reordered config write reports its single problem once", async () => {
    const result = await run(
      "config",
      "--project",
      "CORE",
      "set",
      "delivery-rank-order",
      "priority_first"
    );
    const message = result.stdout + result.stderr;
    expect(result.code).toBe(2);
    expect(message.match(/Use dispatch config set <setting> <value> --project KEY/g)).toHaveLength(
      1
    );
    expect(message).toContain("1 problem");
    expect(requests).toEqual([]);
  });

  test.each(["block", "warn"] as const)(
    "refuses an unclassified write in %s mode",
    async (mode) => {
      writeAskgateRecord(join(home, "sessions", session), selfOwner(home), mode);
      const result = await run(
        "config",
        "set",
        "legion-daemon",
        "https://daemon.internal.example",
        "--project",
        "CORE"
      );
      expect(result.code).toBe(1);
      expect(result.stdout + result.stderr).toContain("AskGate");
      const message = result.stdout + result.stderr;
      expect(message).toContain("dispatch config set");
      expect(message).toContain("single quotes");
      expect(message).not.toContain("--value-file");
      expect(message).not.toContain("AskGate reviews");
      expect(requests).toEqual([]);
    }
  );

  test.each(["block", "warn"] as const)(
    "refuses unclassified unset in %s mode and permits marker-free reads",
    async (mode) => {
      current = "https://daemon.internal.example";
      writeAskgateRecord(join(home, "sessions", session), selfOwner(home), mode);
      const unset = await run("config", "unset", "legion-daemon", "--project", "CORE");
      expect(unset.code).toBe(1);
      const message = unset.stdout + unset.stderr;
      expect(message).toContain("dispatch config unset");
      expect(message).not.toContain("--value-file");
      expect(message).not.toContain("AskGate reviews");
      expect(unset.stdout + unset.stderr).toContain("AskGate");
      expect(requests).toEqual([]);
      expect(current).toBe("https://daemon.internal.example");
      const get = await run("config", "get", "legion-daemon", "--project", "CORE");
      expect(get.code).toBe(0);
      expect(get.stdout).toContain("https://daemon.internal.example");
      const list = await run("config", "list", "--project", "CORE");
      expect(list.code).toBe(0);
      expect(list.stdout).toContain("https://daemon.internal.example");
      expect(requests.every((request) => request.method === "GET")).toBe(true);
    }
  );

  test("dry run refuses an unknown setting before a request", async () => {
    const result = await run(
      "config",
      "set",
      "unknown-setting",
      "value",
      "--project",
      "CORE",
      "--dry-run"
    );
    expect(result.code).toBe(2);
    expect(result.stdout + result.stderr).toContain("unknown-setting");
    expect(requests).toEqual([]);
  });

  test.each([
    ["architecture-sources/owner/repo", "  "],
    ["spec-sources/owner/invalid name", "main"],
  ])("dry run refuses invalid source %s", async (setting, branch) => {
    const result = await run("config", "set", setting, branch, "--project", "CORE", "--dry-run");
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("dry run refuses a project setting without a project", async () => {
    const result = await run("config", "get", "legion-daemon", "--dry-run");
    expect(result.code).toBe(2);
    expect(result.stdout + result.stderr).toContain("project");
    expect(requests).toEqual([]);
  });

  test("an invalid project is not reported as missing", async () => {
    const result = await run("config", "get", "legion-daemon", "--project", "bad", "--dry-run");
    expect(result.code).toBe(2);
    expect(result.stdout + result.stderr).toContain("project is not a project key");
    expect(result.stdout + result.stderr).not.toContain("requires --project");
    expect(requests).toEqual([]);
  });

  test("help explains that setting delivery replaces the whole record", async () => {
    const result = await run("config", "--help");
    expect(result.code).toBe(0);
    expect(result.stdout).toContain("Delivery JSON replaces the whole record");
    expect(result.stdout).toContain("read the current value first");
  });

  test("a project setting does not infer its project from LEGION_ISSUE", async () => {
    legionIssue = "CORE-10";
    const result = await run("config", "get", "legion-daemon");
    expect(result.code).toBe(2);
    expect(result.stdout + result.stderr).toContain("--project");
    expect(requests).toEqual([]);
  });

  test.each([
    { args: ["set", "not-a-setting", "value", "--project", "CORE"] },
    { args: ["set", "legion-daemon", "https://daemon.internal.example"] },
    { args: ["set", "architecture-sources/owner/repo", " ", "--project", "CORE"] },
    { args: ["set", "delivery", "[]"] },
    { args: ["unset", "default-assignee", "--project", "CORE"] },
  ])("refuses invalid config inputs before making a request: %j", async ({ args }) => {
    const result = await run("config", ...args);
    expect(result.code).toBe(2);
    expect(requests).toEqual([]);
  });

  test("list without a project names every setting and scopes unavailable project values", async () => {
    const result = await run("config", "list");
    expect(result.code).toBe(0);
    expect(JSON.parse(result.stdout)).toEqual([
      { setting: "legion-daemon", scope: "project" },
      { setting: "default-repository", scope: "project" },
      { setting: "default-assignee", scope: "project" },
      { setting: "gated-steps", scope: "project" },
      { setting: "proven-sessions", scope: "project" },
      { setting: "architecture-sources", scope: "project" },
      { setting: "spec-sources", scope: "project" },
      { setting: "delivery-rank-order", scope: "project" },
      { setting: "new-issue", scope: "deployment", value: { label: "", session: "" } },
      { setting: "delivery", scope: "deployment", value: null },
    ]);
    expect(result.stderr).toContain("--project KEY");
    expect(requests.map(({ method, path }) => ({ method, path }))).toEqual([
      { method: "GET", path: "/api/v1/settings/new-issue" },
      { method: "GET", path: "/api/v1/settings/delivery" },
    ]);
  });

  test("list with a project returns a scoped row for each value and refusal", async () => {
    current = "https://daemon.internal.example";
    const result = await run("config", "list", "--project", "CORE");
    expect(result.code).toBe(0);
    expect(result.stderr).not.toContain("--project KEY");
    expect(JSON.parse(result.stdout)).toEqual([
      {
        setting: "legion-daemon",
        scope: "project",
        value: { project: "CORE", state_url: "https://daemon.internal.example" },
      },
      { setting: "default-repository", scope: "project", value: null },
      {
        setting: "default-assignee",
        scope: "project",
        error: expect.stringContaining("OAUTH_SCOPE_REQUIRED"),
      },
      { setting: "gated-steps", scope: "project", value: [] },
      { setting: "proven-sessions", scope: "project", value: false },
      { setting: "architecture-sources", scope: "project", value: [] },
      { setting: "spec-sources", scope: "project", value: [] },
      { setting: "delivery-rank-order", scope: "project", value: "priority_first" },
      { setting: "new-issue", scope: "deployment", value: { label: "", session: "" } },
      { setting: "delivery", scope: "deployment", value: null },
    ]);
    expect(requests.filter((request) => request.path === "/api/v1/projects")).toHaveLength(1);
  });

  test("lists readable settings even when another setting is refused", async () => {
    current = "https://daemon.internal.example";
    const result = await run("config", "list", "--project", "CORE");
    expect(result.code).toBe(0);
    expect(result.stdout).toContain("https://daemon.internal.example");
    expect(result.stdout).toContain("OAUTH_SCOPE_REQUIRED");
    expect(requests.filter((request) => request.path === "/api/v1/projects")).toHaveLength(1);
  });

  test("list exits with failure when no setting can be read", async () => {
    rejectReads = true;
    const result = await run("config", "list", "--project", "CORE");
    expect(result.code).toBe(1);
    expect(result.stdout + result.stderr).toContain("UNAUTHORIZED");
  });

  test.each([{ args: [] }, { args: ["--project", "CORE"] }])(
    "refused reads remain scoped rows: %j",
    async ({ args }) => {
      rejectReads = true;
      const result = await run("config", "list", ...args);
      expect(result.code).toBe(1);
      const rows = JSON.parse(result.stdout) as {
        setting: string;
        scope: string;
        error?: string;
        value?: unknown;
      }[];
      expect(rows).toHaveLength(10);
      for (const row of rows) {
        expect(["project", "deployment"]).toContain(row.scope);
        if (row.scope === "deployment" || args.length > 0) {
          expect(row.error).toContain("UNAUTHORIZED");
          expect(row).not.toHaveProperty("value");
        } else {
          expect(row).not.toHaveProperty("value");
          expect(row).not.toHaveProperty("error");
        }
      }
    }
  );
  test("reads deployment and project settings", async () => {
    const newIssue = await run("config", "get", "new-issue");
    expect(newIssue.code).toBe(0);
    expect(JSON.parse(newIssue.stdout)).toEqual({ label: "", session: "" });
    const rank = await run("config", "get", "delivery-rank-order", "--project", "CORE");
    expect(rank.code).toBe(0);
    expect(rank.stdout).toContain("priority_first");
  });

  test.each(["html", "invalid-json", "empty-200"] as const)(
    "refuses a non-JSON %s write response",
    async (reply) => {
      writeReply = reply;
      const result = await run(
        "config",
        "set",
        "legion-daemon",
        "https://daemon.internal.example",
        "--project",
        "CORE"
      );
      expect(result.code).toBe(1);
      expect(result.stdout + result.stderr).toContain("may have");
    }
  );

  test("refuses an unexpected JSON 202 without retrying the write", async () => {
    writeReply = "json-202";
    const result = await run(
      "config",
      "set",
      "legion-daemon",
      "https://daemon.internal.example",
      "--project",
      "CORE"
    );
    expect(result.code).toBe(1);
    expect(result.stdout + result.stderr).toContain("202");
    expect(result.stdout + result.stderr).toContain("may have");
    expect(requests).toHaveLength(1);
    expect(current).toBeNull();
  });

  test("refuses an empty 200 instead of a daemon delete's 204", async () => {
    expect(
      (
        await run(
          "config",
          "set",
          "legion-daemon",
          "https://daemon.internal.example",
          "--project",
          "CORE"
        )
      ).code
    ).toBe(0);
    writeReply = "empty-200";
    const result = await run("config", "unset", "legion-daemon", "--project", "CORE");
    expect(result.code).toBe(1);
    expect(result.stdout + result.stderr).toContain("may have");
  });
  test("reports the server's refusal of a project-scoped credential", async () => {
    refusal = true;
    const result = await run(
      "config",
      "set",
      "legion-daemon",
      "https://daemon.internal.example",
      "--project",
      "CORE"
    );
    expect(result.code).toBe(1);
    expect(result.stdout + result.stderr).toContain("PROJECT_SCOPE_DEPLOYMENT");
    expect(current).toBeNull();
  });
});
