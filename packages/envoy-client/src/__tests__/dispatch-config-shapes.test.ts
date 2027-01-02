import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { dispatchEntry } from "../../test/dispatch-entry";

type ListRow = { setting: string; scope: string; value?: unknown; error?: string };

const entry = dispatchEntry();
const makeDirectory = temporaryDirectories("dispatch-config-shapes");
const actor = "settings-session";
let home: string;
let server: Bun.Server<undefined>;
let requests: {
  method: string;
  path: string;
  query: string;
  body: Record<string, unknown> | null;
}[];
let project: {
  key: string;
  default_repository?: string;
  gated_steps: string[];
  proven_sessions: boolean;
};
let assignee: string;
type Part = { readonly branch: string } | null;
let sources: Record<string, { readonly architecture: Part; readonly spec: Part }>;
let newIssue: { label: string; session: string };
let recipients: object | undefined;
let otherProjects: number;

beforeEach(() => {
  home = makeDirectory();
  requests = [];
  project = { key: "CORE", gated_steps: [], proven_sessions: false };
  assignee = "old@example.com";
  sources = {};
  otherProjects = 0;
  newIssue = { label: "", session: "" };
  recipients = undefined;
  server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname;
      const text = await request.text();
      const body = text ? (JSON.parse(text) as Record<string, unknown>) : null;
      requests.push({ method: request.method, path, query: url.search, body });
      const writer = body?.["actor"];
      if (
        request.method !== "GET" &&
        (!writer ||
          typeof writer !== "object" ||
          !("kind" in writer) ||
          writer.kind !== "session" ||
          !("id" in writer) ||
          writer.id !== actor)
      )
        return Response.json(
          { code: "ACTOR_KIND", error: "acting session required" },
          { status: 400 }
        );
      const page = (rows: readonly unknown[]) => {
        const limit = Math.min(Number(url.searchParams.get("limit") ?? 50), 200);
        const offset = Number(url.searchParams.get("offset") ?? 0);
        return Response.json({
          items: rows.slice(offset, offset + limit),
          total: rows.length,
          limit,
          offset,
        });
      };
      if (path === "/api/v2/projects" && request.method === "GET") {
        const assigned = url.searchParams.get("include") === "default_assignee";
        const others = Array.from({ length: otherProjects }, (_, at) => ({
          key: `OTHER${at}`,
          default_repository: "other/wrong",
          gated_steps: ["criteria"],
          proven_sessions: false,
          ...(assigned ? { default_assignee: "wrong@example.com" } : {}),
        }));
        return page([
          ...others,
          { ...project, ...(assigned ? { default_assignee: assignee } : {}) },
        ]);
      }
      if (path === "/api/v2/settings") {
        const change = body?.["new_issue"];
        if (change === null) newIssue = { label: "environment", session: "env-session" };
        else if (change !== undefined) newIssue = change as typeof newIssue;
        return Response.json({
          new_issue: newIssue,
          text_model: { model_configured: true },
          credential_broker: null,
          left_out: ["push"],
          ...(request.method === "GET" ? {} : { write_recipients: recipients }),
        });
      }
      if (path === "/api/v2/projects/CORE" && request.method === "PATCH") {
        const { default_repository, default_assignee, proven_sessions } = body ?? {};
        if (default_repository === null) delete project.default_repository;
        else if (default_repository !== undefined)
          project.default_repository = default_repository as string;
        if (default_assignee !== undefined) assignee = default_assignee as string;
        if (proven_sessions !== undefined) project.proven_sessions = proven_sessions as boolean;
        return Response.json({
          ...project,
          ...(default_assignee === undefined ? {} : { default_assignee: assignee }),
        });
      }
      if (path === "/api/v2/projects/CORE" && url.search === "?include=sources") {
        return Response.json({
          ...project,
          sources: Object.entries(sources).map(([repo, parts]) => ({ repo, ...parts })),
        });
      }
      const source = /^\/api\/v2\/projects\/CORE\/sources\/([^/]+\/[^/]+)$/.exec(path);
      const repo = source?.[1]?.toLowerCase();
      if (repo !== undefined && request.method === "PUT") {
        const { architecture, spec } = body as { architecture: Part; spec: Part };
        sources[repo] = { architecture, spec };
        return Response.json({ repo, architecture, spec, write_recipients: recipients });
      }
      if (repo !== undefined && request.method === "DELETE") {
        delete sources[repo];
        return new Response(null, { status: 204 });
      }
      return Response.json({ code: "NOT_FOUND", error: path }, { status: 404 });
    },
  });
});
afterEach(() => server?.stop(true));

async function run(...args: string[]) {
  const child = Bun.spawn([process.execPath, entry, "config", ...args], {
    cwd: home,
    env: {
      ...bunCacheOff,
      HOME: home,
      XDG_CONFIG_HOME: join(home, "config"),
      PATH: process.env["PATH"] ?? "",
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: actor,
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

async function expectValue(setting: string, value: unknown) {
  const result = await run("get", setting, "--project", "CORE");
  expect(result.code, result.stdout + result.stderr).toBe(0);
  expect(JSON.parse(result.stdout)).toEqual(value);
}

describe("config setting shapes through the CLI", () => {
  test("selects the requested project rather than the first row", async () => {
    otherProjects = 1;
    project.default_repository = "acme/correct";
    project.gated_steps = ["spec"];
    project.proven_sessions = true;
    assignee = "correct@example.com";
    for (const [setting, expected] of [
      ["default-repository", "acme/correct"],
      ["gated-steps", ["spec"]],
      ["proven-sessions", true],
      ["default-assignee", "correct@example.com"],
    ] as const)
      await expectValue(setting, expected);

    requests = [];
    const list = await run("list", "--project", "CORE");
    expect(list.code).toBe(0);
    const values = new Map((JSON.parse(list.stdout) as ListRow[]).map((row) => [row.setting, row]));
    expect(values.get("default-repository")).toEqual({
      setting: "default-repository",
      scope: "project",
      value: "acme/correct",
    });
    expect(values.get("gated-steps")).toEqual({
      setting: "gated-steps",
      scope: "project",
      value: ["spec"],
    });
    expect(values.get("proven-sessions")).toEqual({
      setting: "proven-sessions",
      scope: "project",
      value: true,
    });
    expect(values.get("default-assignee")).toEqual({
      setting: "default-assignee",
      scope: "project",
      value: "correct@example.com",
    });
    expect(
      requests
        .filter(({ path }) => path === "/api/v2/projects")
        .map(({ query }) => query)
        .sort()
    ).toEqual(["?include=default_assignee&limit=200&offset=0", "?limit=200&offset=0"]);

    const missing = await run("get", "default-repository", "--project", "ABSENT");
    expect(missing.code).toBe(1);
    expect(missing.stdout + missing.stderr).toContain("not found");
    expect(missing.stdout + missing.stderr).not.toContain("other/wrong");
    const missingList = await run("list", "--project", "ABSENT");
    expect(missingList.code).toBe(0);
    const absentValues = new Map(
      (JSON.parse(missingList.stdout) as ListRow[]).map((row) => [row.setting, row])
    );
    for (const setting of [
      "default-repository",
      "gated-steps",
      "proven-sessions",
      "default-assignee",
    ]) {
      expect(absentValues.get(setting)).toEqual({
        setting,
        scope: "project",
        error: expect.stringContaining("not found"),
      });
    }
    expect(missingList.stdout).not.toContain("other/wrong");
    expect(missingList.stdout).not.toContain("wrong@example.com");
  });

  test("reads every page of the projects and each source of a project", async () => {
    otherProjects = 200;
    project.default_repository = "acme/last";
    assignee = "last@example.com";
    await expectValue("default-repository", "acme/last");
    await expectValue("default-assignee", "last@example.com");
    const names = Array.from({ length: 201 }, (_, at) => `acme/r${at}`);
    sources = Object.fromEntries(
      names.map((name) => [name, { architecture: { branch: "main" }, spec: { branch: "release" } }])
    );
    for (const [setting, branch] of [
      ["architecture-sources", "main"],
      ["spec-sources", "release"],
    ] as const) {
      await expectValue(
        setting,
        names.map((repo) => ({ project: "CORE", repo, branch }))
      );
    }
    const list = await run("list", "--project", "CORE");
    const rows = JSON.parse(list.stdout) as ListRow[];
    expect(rows.find((row) => row.setting === "default-repository")?.value).toBe("acme/last");
    expect(rows.find((row) => row.setting === "architecture-sources")?.value).toHaveLength(201);
    expect(rows.find((row) => row.setting === "spec-sources")?.value).toHaveLength(201);
  });

  test("sets new-issue defaults and restores the environment on unset", async () => {
    const value = { label: "intake", session: "session-1" };
    const set = await run("set", "new-issue", JSON.stringify(value));
    expect(set.code, set.stdout + set.stderr).toBe(0);
    expect(JSON.parse(set.stdout)).toEqual(value);
    const read = await run("get", "new-issue");
    expect(read.code).toBe(0);
    expect(JSON.parse(read.stdout)).toEqual(value);
    const unset = await run("unset", "new-issue");
    expect(unset.code, unset.stdout + unset.stderr).toBe(0);
    expect(JSON.parse(unset.stdout)).toBeNull();
    const cleared = await run("get", "new-issue");
    expect(cleared.code).toBe(0);
    expect(JSON.parse(cleared.stdout)).toEqual({ label: "environment", session: "env-session" });
    const writer = expect.objectContaining({ kind: "session", id: actor });
    expect(
      requests
        .filter(({ method }) => method !== "GET")
        .map(({ method, path, body }) => ({ method, path, body }))
    ).toEqual([
      {
        method: "PATCH",
        path: "/api/v2/settings",
        body: { new_issue: value, actor: writer },
      },
      { method: "PATCH", path: "/api/v2/settings", body: { new_issue: null, actor: writer } },
    ]);
  });

  test("prints who a new-issue write reached beside the setting alone", async () => {
    recipients = { known: true, items: [], event_ids: [] };
    const value = { label: "intake", session: "session-1" };
    const set = await run("set", "new-issue", JSON.stringify(value));
    expect(JSON.parse(set.stdout)).toEqual({ ...value, write_recipients: recipients });
    const unset = await run("unset", "new-issue");
    expect(JSON.parse(unset.stdout)).toEqual({ value: null, write_recipients: recipients });
  });

  test("gated steps can be read but not changed by config", async () => {
    project.gated_steps = ["spec"];
    await expectValue("gated-steps", ["spec"]);
    requests = [];
    for (const args of [
      ["set", "gated-steps", '["criteria"]', "--project", "CORE"],
      ["unset", "gated-steps", "--project", "CORE"],
    ]) {
      const refused = await run(...args);
      expect(refused.code).toBe(2);
      expect(refused.stdout + refused.stderr).toContain("daemon publishes");
    }
    expect(requests).toEqual([]);
  });

  test("round-trips the default repository and proven sessions", async () => {
    for (const [setting, value, expected, cleared] of [
      ["default-repository", "acme/widgets", "acme/widgets", null],
      ["proven-sessions", "true", true, false],
    ] as const) {
      expect((await run("set", setting, value, "--project", "CORE")).code).toBe(0);
      await expectValue(setting, expected);
      expect((await run("unset", setting, "--project", "CORE")).code).toBe(0);
      await expectValue(setting, cleared);
    }
    expect(
      requests
        .filter((request) => request.method !== "GET")
        .map(({ method, path, query, body }) => {
          const { actor: _actor, ...fields } = body ?? {};
          return { method, path, query, fields };
        })
    ).toEqual(
      [
        { fields: { default_repository: "acme/widgets" }, query: "" },
        { fields: { default_repository: null }, query: "" },
        { fields: { proven_sessions: true }, query: "" },
        { fields: { proven_sessions: false }, query: "?session=settings-session" },
      ].map((write) => ({ method: "PATCH", path: "/api/v2/projects/CORE", ...write }))
    );
  });

  const SOURCE_SETTINGS = [
    ["architecture-sources", "architecture", "spec"],
    ["spec-sources", "spec", "architecture"],
  ] as const;

  test.each(SOURCE_SETTINGS)("round-trips %s", async (setting, part, other) => {
    const source = `${setting}/acme/widgets`;
    const path = "/api/v2/projects/CORE/sources/acme/widgets";
    const writer = expect.objectContaining({ kind: "session", id: actor });
    const set = await run("set", source, "main", "--project", "CORE");
    expect(set.code, set.stdout + set.stderr).toBe(0);
    expect(JSON.parse(set.stdout)).toEqual({
      repo: "acme/widgets",
      [part]: { branch: "main" },
      [other]: null,
    });
    await expectValue(setting, [{ project: "CORE", repo: "acme/widgets", branch: "main" }]);
    const unset = await run("unset", source, "--project", "CORE");
    expect(unset.code, unset.stdout + unset.stderr).toBe(0);
    expect(JSON.parse(unset.stdout)).toBeNull();
    await expectValue(setting, []);
    expect(requests.filter((request) => request.method !== "GET")).toEqual([
      {
        method: "PUT",
        path,
        query: "",
        body: { [part]: { branch: "main" }, [other]: null, actor: writer },
      },
      { method: "DELETE", path, query: "", body: { actor: writer } },
    ]);
  });

  test.each(SOURCE_SETTINGS)(
    "a write of %s leaves what else the project reads from the repository",
    async (setting, part, other) => {
      const kept = { branch: "kept" };
      sources = {
        "acme/widgets": { architecture: null, spec: null, [other]: kept },
      };
      recipients = { known: true, items: [], event_ids: [] };
      const source = `${setting}/Acme/Widgets`;
      const set = await run("set", source, "main", "--project", "CORE");
      expect(set.code, set.stdout + set.stderr).toBe(0);
      expect(sources["acme/widgets"]).toEqual({
        architecture: null,
        spec: null,
        [part]: { branch: "main" },
        [other]: kept,
      });
      const unset = await run("unset", source, "--project", "CORE");
      expect(unset.code, unset.stdout + unset.stderr).toBe(0);
      expect(JSON.parse(unset.stdout)).toEqual({ value: null, write_recipients: recipients });
      expect(sources["acme/widgets"]).toEqual({ architecture: null, spec: null, [other]: kept });
      const sent = requests.length;
      const again = await run("unset", source, "--project", "CORE");
      expect(again.code).toBe(1);
      expect(again.stdout + again.stderr).toContain(
        `SOURCE_NOT_FOUND: no ${part} source from acme/widgets configured for CORE`
      );
      expect(requests.slice(sent).map(({ method }) => method)).toEqual(["GET"]);
    }
  );

  test.each([
    [
      ["default-assignee", "new@example.com"],
      "PATCH",
      "/api/v2/projects/CORE",
      "?session=settings-session",
      { default_assignee: "new@example.com" },
    ],
    [
      ["default-repository", "acme/widgets"],
      "PATCH",
      "/api/v2/projects/CORE",
      "",
      { default_repository: "acme/widgets" },
    ],
    [["proven-sessions", "true"], "PATCH", "/api/v2/projects/CORE", "", { proven_sessions: true }],
    [
      ["proven-sessions", "false"],
      "PATCH",
      "/api/v2/projects/CORE",
      "?session=settings-session",
      { proven_sessions: false },
    ],
  ] as const)("set %j sends %s %s%s", async (args, method, path, query, fields) => {
    const set = await run("set", ...args, "--project", "CORE");
    expect(set.code, set.stdout + set.stderr).toBe(0);
    expect(requests).toEqual([
      {
        method,
        path,
        query,
        body: { ...fields, actor: expect.objectContaining({ kind: "session", id: actor }) },
      },
    ]);
  });

  test("sets a default assignee but refuses to clear it", async () => {
    expect(
      (await run("set", "default-assignee", "new@example.com", "--project", "CORE")).code
    ).toBe(0);
    await expectValue("default-assignee", "new@example.com");
    expect((await run("unset", "default-assignee", "--project", "CORE")).code).toBe(2);
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(1);
    expect(requests.find((request) => request.method === "PATCH")?.query).toBe(
      "?session=settings-session"
    );
  });

  test("writes back a new-issue read", async () => {
    const value = { label: "intake", session: "session-1" };
    newIssue = value;
    const read = await run("get", "new-issue");
    expect(read.code).toBe(0);
    const set = await run("set", "new-issue", read.stdout);
    expect(set.code, set.stdout + set.stderr).toBe(0);
    expect(requests.filter(({ method }) => method === "PATCH").map(({ body }) => body)).toEqual([
      { new_issue: value, actor: expect.objectContaining({ kind: "session", id: actor }) },
    ]);
  });

  test.each([
    "actor",
    "Actor",
    "ACTOR",
    "label_typo",
    "__proto__",
    "constructor",
    "write_recipients",
  ])("refuses a %s key that no new-issue field declares, and sends nothing", async (key) => {
    const value = {
      [key]: { kind: "session", id: "another-session" },
      label: "intake",
      session: "session-1",
    };
    const refused = await run("set", "new-issue", JSON.stringify(value));
    expect(refused.code, refused.stdout + refused.stderr).toBe(2);
    expect(refused.stdout + refused.stderr).toContain(`"${key}"`);
    expect(requests).toEqual([]);
  });
});
