import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { join, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

type ListRow = { setting: string; scope: string; value?: unknown; error?: string };

const entry = resolve(import.meta.dir, "../../bin/dispatch.ts");
const makeDirectory = temporaryDirectories("dispatch-config-shapes");
const actor = "settings-session";
let home: string;
let server: Bun.Server<undefined>;
let requests: {
  method: string;
  path: string;
  query: string;
  body: Record<string, unknown> | null;
  rawBody: string;
  contentType: string | null;
}[];
let project: {
  key: string;
  default_repo?: string;
  gated_steps: string[];
  proven_sessions: boolean;
};
let assignee: string;
let sources: Record<string, Record<string, string>>;
let delivery: Record<string, unknown> | null;
let newIssue: { label: string; session: string };
let multipleProjects: boolean;

beforeEach(() => {
  home = makeDirectory();
  requests = [];
  project = { key: "CORE", gated_steps: [], proven_sessions: false };
  assignee = "old@example.com";
  sources = { "architecture-sources": {}, "spec-sources": {} };
  delivery = null;
  multipleProjects = false;
  newIssue = { label: "", session: "" };
  server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname;
      const text = await request.text();
      const body = text ? (JSON.parse(text) as Record<string, unknown>) : null;
      requests.push({
        method: request.method,
        path,
        query: url.search,
        body,
        rawBody: text,
        contentType: request.headers.get("Content-Type"),
      });
      const queryWriter =
        request.method === "DELETE" &&
        (path === "/api/v1/projects/CORE/proven-sessions" ||
          path.startsWith("/api/v1/projects/CORE/spec-sources/"));
      const writer = queryWriter
        ? { kind: "session", id: url.searchParams.get("session") }
        : body?.actor;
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
      if (path === "/api/v1/projects" && request.method === "GET") {
        const other = {
          key: "OTHER",
          default_repo: "other/wrong",
          gated_steps: ["criteria"],
          proven_sessions: false,
        };
        return Response.json(multipleProjects ? [other, project] : [project]);
      }
      if (path === "/api/v1/settings/project-default-assignees" && request.method === "GET") {
        const other = { project: "OTHER", assignee: "wrong@example.com" };
        return Response.json(
          multipleProjects
            ? [other, { project: "CORE", assignee }]
            : [{ project: "CORE", assignee }]
        );
      }
      if (path === "/api/v1/settings/delivery") {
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
      if (path === "/api/v1/settings/new-issue") {
        if (request.method === "PUT") {
          newIssue = { label: String(body?.label), session: String(body?.session) };
        }
        if (request.method === "DELETE") {
          newIssue = { label: "environment", session: "env-session" };
          return new Response(null, { status: 204 });
        }
        return Response.json(newIssue);
      }
      const prefix = "/api/v1/projects/CORE/";
      if (!path.startsWith(prefix))
        return Response.json({ code: "NOT_FOUND", error: path }, { status: 404 });
      const rest = path.slice(prefix.length);
      if (rest === "default-repository" && request.method === "PUT") {
        if (body?.repo === null) delete project.default_repo;
        else project.default_repo = body?.repo as string;
      } else if (rest === "gated-steps" && request.method === "PUT") {
        project.gated_steps = body?.steps as string[];
      } else if (rest === "proven-sessions") {
        project.proven_sessions = request.method === "PUT";
      } else if (rest === "default-assignee" && request.method === "PUT") {
        assignee = body?.assignee as string;
      } else {
        const [kind, owner, repo] = rest.split("/");
        if (!kind || !Object.hasOwn(sources, kind))
          return Response.json({ code: "NOT_FOUND", error: rest }, { status: 404 });
        const table = sources[kind] as Record<string, string>;
        if (request.method === "GET")
          return Response.json(
            Object.entries(table).map(([name, branch]) => ({ repo: name, branch }))
          );
        const name = `${owner}/${repo}`;
        if (request.method === "PUT") table[name] = body?.branch as string;
        else if (request.method === "DELETE") {
          delete table[name];
          return new Response(null, { status: 204 });
        } else return Response.json({ code: "NOT_FOUND", error: rest }, { status: 404 });
      }
      return Response.json(project);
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
      PATH: process.env.PATH ?? "",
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
    multipleProjects = true;
    project.default_repo = "acme/correct";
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
    expect(requests.filter((request) => request.path === "/api/v1/projects")).toHaveLength(1);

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
        .filter(({ path, method }) => path === "/api/v1/settings/new-issue" && method !== "GET")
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
        .map(({ method, path, body }) => ({
          method,
          path,
          value: body?.repo ?? body?.steps ?? null,
        }))
    ).toEqual([
      { method: "PUT", path: "/api/v1/projects/CORE/default-repository", value: "acme/widgets" },
      { method: "PUT", path: "/api/v1/projects/CORE/default-repository", value: null },
      { method: "PUT", path: "/api/v1/projects/CORE/proven-sessions", value: null },
      { method: "DELETE", path: "/api/v1/projects/CORE/proven-sessions", value: null },
    ]);
    expect(
      requests.find(
        (request) => request.method === "DELETE" && request.path.endsWith("/proven-sessions")
      )?.query
    ).toBe("?session=settings-session");
    expect(
      requests.find(
        (request) => request.method === "DELETE" && request.path.endsWith("/proven-sessions")
      )
    ).toMatchObject({ body: null, rawBody: "", contentType: null });
  });

  test.each(["architecture-sources", "spec-sources"])("round-trips %s", async (setting) => {
    const source = `${setting}/acme/widgets`;
    expect((await run("set", source, "main", "--project", "CORE")).code).toBe(0);
    await expectValue(setting, [{ repo: "acme/widgets", branch: "main" }]);
    expect((await run("unset", source, "--project", "CORE")).code).toBe(0);
    await expectValue(setting, []);
    expect(
      requests
        .filter((request) => request.method !== "GET")
        .map(({ method, path, body }) => ({ method, path, branch: body?.branch ?? null }))
    ).toEqual([
      { method: "PUT", path: `/api/v1/projects/CORE/${setting}/acme/widgets`, branch: "main" },
      { method: "DELETE", path: `/api/v1/projects/CORE/${setting}/acme/widgets`, branch: null },
    ]);
    if (setting === "spec-sources") {
      expect(requests.find((request) => request.method === "DELETE")?.query).toBe(
        "?session=settings-session"
      );
      expect(requests.find((request) => request.method === "DELETE")).toMatchObject({
        body: null,
        rawBody: "",
        contentType: null,
      });
    }
  });

  test.each([
    [
      ["default-assignee", "new@example.com"],
      "PUT",
      "/api/v1/projects/CORE/default-assignee",
      "?session=settings-session",
      { assignee: "new@example.com" },
    ],
    [
      ["default-repository", "acme/widgets"],
      "PUT",
      "/api/v1/projects/CORE/default-repository",
      "",
      { repo: "acme/widgets" },
    ],
    [["proven-sessions", "true"], "PUT", "/api/v1/projects/CORE/proven-sessions", "", {}],
    [
      ["proven-sessions", "false"],
      "DELETE",
      "/api/v1/projects/CORE/proven-sessions",
      "?session=settings-session",
      null,
    ],
    [
      ["architecture-sources/acme/infra", "main"],
      "PUT",
      "/api/v1/projects/CORE/architecture-sources/acme/infra",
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
    expect(
      requests.map(({ rawBody: _rawBody, contentType: _contentType, ...request }) => request)
    ).toEqual([
      {
        method,
        path,
        query,
        body:
          fields === null
            ? null
            : { ...fields, actor: expect.objectContaining({ kind: "session", id: actor }) },
      },
    ]);
    expect(requests[0]?.contentType).toBe(fields === null ? null : "application/json");
    if (fields === null) expect(requests[0]?.rawBody).toBe("");
  });

  test("sets a default assignee but refuses to clear it", async () => {
    expect(
      (await run("set", "default-assignee", "new@example.com", "--project", "CORE")).code
    ).toBe(0);
    await expectValue("default-assignee", "new@example.com");
    expect((await run("unset", "default-assignee", "--project", "CORE")).code).toBe(2);
    expect(requests.filter((request) => request.method !== "GET")).toHaveLength(1);
    expect(requests.find((request) => request.method === "PUT")?.query).toBe(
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
