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
let sources: Record<string, Record<string, string>>;
let delivery: Record<string, unknown> | null;
let newIssue: { label: string; session: string };
let otherProjects: number;

beforeEach(() => {
  home = makeDirectory();
  requests = [];
  project = { key: "CORE", gated_steps: [], proven_sessions: false };
  assignee = "old@example.com";
  sources = { "architecture-sources": {}, "spec-sources": {} };
  delivery = null;
  otherProjects = 0;
  newIssue = { label: "", session: "" };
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
      if (path === "/api/v2/settings/delivery") {
        if (request.method === "PUT") {
          const { last_event_at, last_reconcile_at, last_error } = delivery ?? {};
          delivery = {
            ...body,
            actor: undefined,
            ...(last_event_at === undefined ? {} : { last_event_at }),
            ...(last_reconcile_at === undefined ? {} : { last_reconcile_at }),
            ...(last_error === undefined ? {} : { last_error }),
          };
        }
        return Response.json(delivery);
      }
      if (path === "/api/v2/settings/new-issue") {
        if (request.method === "PUT") {
          newIssue = { label: String(body?.["label"]), session: String(body?.["session"]) };
        }
        if (request.method === "DELETE") {
          newIssue = { label: "environment", session: "env-session" };
          return new Response(null, { status: 204 });
        }
        return Response.json(newIssue);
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
      const source = /^\/api\/(v[12])\/projects\/CORE\/([a-z-]+)(?:\/([^/]+)\/([^/]+))?$/.exec(
        path
      );
      const [, version, kind, owner, repo] = source ?? [];
      const table = kind === undefined ? undefined : sources[kind];
      if (table === undefined || version !== (kind === "spec-sources" ? "v1" : "v2"))
        return Response.json({ code: "NOT_FOUND", error: path }, { status: 404 });
      if (request.method === "GET") {
        const rows = Object.entries(table).map(([name, branch]) => ({ repo: name, branch }));
        return version === "v1" ? Response.json(rows) : page(rows);
      }
      const name = `${owner}/${repo}`;
      if (request.method === "PUT") {
        table[name] = body?.["branch"] as string;
        return Response.json({ repo: name, branch: body?.["branch"] });
      }
      if (request.method === "DELETE") {
        delete table[name];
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

  test("reads every page of the projects and of a project's architecture sources", async () => {
    otherProjects = 200;
    project.default_repository = "acme/last";
    assignee = "last@example.com";
    await expectValue("default-repository", "acme/last");
    await expectValue("default-assignee", "last@example.com");
    const names = Array.from({ length: 201 }, (_, at) => `acme/r${at}`);
    sources["architecture-sources"] = Object.fromEntries(names.map((name) => [name, "main"]));
    await expectValue(
      "architecture-sources",
      names.map((repo) => ({ repo, branch: "main" }))
    );
    const list = await run("list", "--project", "CORE");
    const rows = JSON.parse(list.stdout) as ListRow[];
    expect(rows.find((row) => row.setting === "default-repository")?.value).toBe("acme/last");
    expect(rows.find((row) => row.setting === "architecture-sources")?.value).toHaveLength(201);
  });

  test("sets new-issue defaults and restores the environment on unset", async () => {
    const value = { label: "intake", session: "session-1" };
    const set = await run("set", "new-issue", JSON.stringify(value));
    expect(set.code, set.stdout + set.stderr).toBe(0);
    const read = await run("get", "new-issue");
    expect(read.code).toBe(0);
    expect(JSON.parse(read.stdout)).toEqual(value);
    const unset = await run("unset", "new-issue");
    expect(unset.code, unset.stdout + unset.stderr).toBe(0);
    const cleared = await run("get", "new-issue");
    expect(cleared.code).toBe(0);
    expect(JSON.parse(cleared.stdout)).toEqual({ label: "environment", session: "env-session" });
    expect(
      requests
        .filter(({ path, method }) => path === "/api/v2/settings/new-issue" && method !== "GET")
        .map(({ method }) => method)
    ).toEqual(["PUT", "DELETE"]);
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

  test.each(["architecture-sources", "spec-sources"])("round-trips %s", async (setting) => {
    const source = `${setting}/acme/widgets`;
    const base = `/api/${setting === "spec-sources" ? "v1" : "v2"}/projects/CORE/${setting}`;
    expect((await run("set", source, "main", "--project", "CORE")).code).toBe(0);
    await expectValue(setting, [{ repo: "acme/widgets", branch: "main" }]);
    expect((await run("unset", source, "--project", "CORE")).code).toBe(0);
    await expectValue(setting, []);
    expect(
      requests
        .filter((request) => request.method !== "GET")
        .map(({ method, path, body }) => ({ method, path, branch: body?.["branch"] ?? null }))
    ).toEqual([
      { method: "PUT", path: `${base}/acme/widgets`, branch: "main" },
      { method: "DELETE", path: `${base}/acme/widgets`, branch: null },
    ]);
    if (setting === "spec-sources") {
      expect(requests.find((request) => request.method === "DELETE")?.query).toBe(
        "?session=settings-session"
      );
    }
  });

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
    [
      ["architecture-sources/acme/infra", "main"],
      "PUT",
      "/api/v2/projects/CORE/architecture-sources/acme/infra",
      "",
      { branch: "main" },
    ],
    [
      ["spec-sources/acme/app", "main"],
      "PUT",
      "/api/v1/projects/CORE/spec-sources/acme/app",
      "",
      { branch: "main" },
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

  test("sets delivery settings but refuses to clear them", async () => {
    const value = {
      deploy_repo: "acme/widgets",
      deploy_workflow_path: ".github/workflows/deploy.yml",
      production_job_names: ["deploy"],
      pr_checks_workflow_path: ".github/workflows/ci.yml",
      population_authors: ["bot"],
    };
    expect((await run("set", "delivery", JSON.stringify(value))).code).toBe(0);
    const read = await run("get", "delivery");
    expect(read.code).toBe(0);
    expect(JSON.parse(read.stdout)).toEqual(value);
    expect((await run("unset", "delivery")).code).toBe(2);
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(1);
  });

  test.each(["new-issue", "delivery"])(
    "writes back a %s read without server fields",
    async (setting) => {
      const writable =
        setting === "new-issue"
          ? { label: "intake", session: "session-1" }
          : {
              deploy_repo: "acme/widgets",
              deploy_workflow_path: ".github/workflows/deploy.yml",
              production_job_names: ["deploy"],
              pr_checks_workflow_path: ".github/workflows/ci.yml",
              population_authors: ["bot"],
            };
      if (setting === "new-issue") newIssue = writable as { label: string; session: string };
      else
        delivery = {
          ...writable,
          last_event_at: null,
          last_reconcile_at: "2025-01-01T00:00:00Z",
          last_error: "previous error",
          updated_by: { kind: "session", id: "other" },
          updated_at: "2025-01-01T00:00:00Z",
        };
      const read = await run("get", setting);
      expect(read.code).toBe(0);
      const set = await run("set", setting, read.stdout);
      expect(set.code, set.stdout + set.stderr).toBe(0);
      const writes = requests.filter(({ method }) => method === "PUT");
      expect(writes).toHaveLength(1);
      expect(writes[0]?.body).toEqual({
        ...writable,
        actor: expect.objectContaining({ kind: "session", id: actor }),
      });
      const after = await run("get", setting);
      expect(JSON.parse(after.stdout)).toEqual(
        setting === "new-issue"
          ? writable
          : {
              ...writable,
              last_event_at: null,
              last_reconcile_at: "2025-01-01T00:00:00Z",
              last_error: "previous error",
            }
      );
    }
  );

  test.each([
    "actor",
    "Actor",
    "ACTOR",
    "deploy_repo_typo",
    "__proto__",
    "constructor",
    "write_recipients",
  ])("refuses a %s key that no delivery field declares, and sends nothing", async (key) => {
    const value = {
      [key]: { kind: "session", id: "another-session" },
      deploy_repo: "acme/widgets",
      deploy_workflow_path: ".github/workflows/deploy.yml",
      production_job_names: ["deploy"],
      pr_checks_workflow_path: ".github/workflows/ci.yml",
      population_authors: ["bot"],
    };
    const refused = await run("set", "delivery", JSON.stringify(value));
    expect(refused.code, refused.stdout + refused.stderr).toBe(2);
    expect(refused.stdout + refused.stderr).toContain(`"${key}"`);
    expect(requests).toEqual([]);
  });
});
