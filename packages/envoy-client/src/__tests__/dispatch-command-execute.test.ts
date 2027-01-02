import { describe, expect, test } from "bun:test";
import type { FakeDispatchCall } from "../../test/fake-dispatch";
import { pageOf } from "../../test/page-answer";
import {
  architectureSource,
  projectBody,
  specSourceBody,
} from "./dispatch-command-surface-responses";
import { run } from "./dispatch-command-test-run";

describe("proven sessions in config and project listings", () => {
  test("set patches the project with the acting session", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "set", setting: "proven-sessions", value: "true", project: "CORE" },
      () => Response.json(projectBody(true))
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "PATCH /api/v2/projects/CORE",
    ]);
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      proven_sessions: true,
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toEqual(projectBody(true));
  });

  test("unset patches the project with the acting session in the query", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", setting: "proven-sessions", project: "CORE" },
      () => Response.json(projectBody(false))
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`)).toEqual(
      ["PATCH /api/v2/projects/CORE?session=session-1"]
    );
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({ proven_sessions: false });
    expect(JSON.parse(answered.text)).toEqual(projectBody(false));
  });

  // If this test fails because it is brittle, delete it.
  test("a refusal prints the server's code before its message", async () => {
    for (const [action, value, code, message] of [
      ["unset", undefined, "OAUTH_SCOPE_REQUIRED", "this route needs the person scope"],
      ["set", "true", "PROJECT_SCOPE", "this token is scoped to project OPS"],
    ] as const) {
      const { result } = run(
        "dispatch_config",
        {
          action,
          setting: "proven-sessions",
          project: "CORE",
          ...(value === undefined ? {} : { value }),
        },
        () => Response.json({ code, error: message }, { status: 403 })
      );
      await expect(result, action).rejects.toThrow(`${code}: ${message}`);
    }
  });

  test("dispatch projects prints proven sessions on only for a project whose row has it", async () => {
    const { result } = run("dispatch_projects", {}, ({ url }) =>
      Response.json(
        pageOf([projectBody(true), { ...projectBody(false), key: "OPS", name: "Ops" }], url)
      )
    );

    const answered = await result;

    expect(answered.text).toBe("CORE Core proven sessions on\nOPS Ops");
    expect(answered.details).toEqual({
      projects: [
        { key: "CORE", name: "Core" },
        { key: "OPS", name: "Ops" },
      ],
    });
  });
});

describe("spec source listing and config removal", () => {
  test("list of a project that names none sends GET and says so", async () => {
    const { result, requests } = run(
      "dispatch_spec_source",
      { action: "list", project: "CORE" },
      ({ url }) => Response.json(pageOf([], url))
    );

    const answered = await result;

    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "GET /api/v2/projects/CORE/spec-sources",
    ]);
    expect(answered.text).toBe("CORE names no spec source.");
    expect(answered.details).toEqual({ project: "CORE", sources: [] });
  });

  test("list prints each source as repo@branch, in the order Dispatch answered", async () => {
    const { result } = run("dispatch_spec_source", { action: "list", project: "CORE" }, ({ url }) =>
      Response.json(
        pageOf(
          [
            specSourceBody("CORE", "acme/app", "release"),
            specSourceBody("CORE", "acme/lib", "main"),
          ],
          url
        )
      )
    );

    const answered = await result;

    expect(answered.text).toBe("Spec sources of CORE:\n- acme/app@release\n- acme/lib@main");
    expect(answered.details).toEqual({
      project: "CORE",
      sources: [
        { repo: "acme/app", branch: "release", enabled: true },
        { repo: "acme/lib", branch: "main", enabled: true },
      ],
    });
  });

  test("config removal sends the acting session and preserves the 204", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", project: "CORE", setting: "spec-sources/acme/app" },
      () => new Response(null, { status: 204 })
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}${call.url.search}`)).toEqual(
      ["DELETE /api/v2/projects/CORE/spec-sources/acme/app?session=session-1"]
    );
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toBeNull();
    expect(answered.details).toEqual({ setting: "spec-sources/acme/app", value: null });
  });
});

describe("lists longer than one page", () => {
  const served = (path: string, rows: readonly unknown[]) => (call: FakeDispatchCall) =>
    call.url.pathname === path
      ? Response.json(pageOf(rows, call.url))
      : Response.json(
          { code: "NO_ROUTE", error: `no route for ${call.url.pathname}` },
          { status: 404 }
        );

  test("projects prints each of 201 projects once, in Dispatch's order", async () => {
    const keys = Array.from({ length: 201 }, (_, at) => `P${1000 - at}`);
    const { result, requests } = run(
      "dispatch_projects",
      {},
      served(
        "/api/v2/projects",
        keys.map((key) => ({
          ...projectBody(false),
          key,
          name: `Project ${key}`,
        }))
      )
    );

    const answered = await result;

    expect(answered.text.split("\n")).toEqual(keys.map((key) => `${key} Project ${key}`));
    expect(answered.details).toEqual({
      projects: keys.map((key) => ({ key, name: `Project ${key}` })),
    });
    expect(requests.map((call) => call.url.search)).toEqual([
      "?limit=200&offset=0",
      "?limit=200&offset=199",
    ]);
  });

  test("architecture-source prints each of 201 sources once, in Dispatch's order", async () => {
    const repos = Array.from({ length: 201 }, (_, at) => `acme/repo-${1000 - at}`);
    const { result, requests } = run(
      "dispatch_architecture_source",
      { action: "list", project: "CORE" },
      served(
        "/api/v2/projects/CORE/architecture-sources",
        repos.map((repo) => architectureSource({ repo }))
      )
    );

    const answered = await result;

    expect(answered.text.split("\n").slice(1)).toEqual(
      repos.map((repo) => `- ${repo}@main: commit abc1234, 3 components`)
    );
    expect(requests.map((call) => call.url.search)).toEqual([
      "?limit=200&offset=0",
      "?limit=200&offset=199",
    ]);
  });

  test("spec-source prints each of 201 sources once, in Dispatch's order", async () => {
    const repos = Array.from({ length: 201 }, (_, at) => `acme/repo-${1000 - at}`);
    const { result, requests } = run(
      "dispatch_spec_source",
      { action: "list", project: "CORE" },
      served(
        "/api/v2/projects/CORE/spec-sources",
        repos.map((repo) => specSourceBody("CORE", repo, "main"))
      )
    );

    const answered = await result;

    expect(answered.text.split("\n").slice(1)).toEqual(repos.map((repo) => `- ${repo}@main`));
    expect(requests.map((call) => call.url.search)).toEqual([
      "?limit=200&offset=0",
      "?limit=200&offset=199",
    ]);
  });
});

describe("architecture source listing and config writes", () => {
  test("config set sends the source branch with the acting session", async () => {
    const source = architectureSource({ last_sync_at: null, last_commit: null, components: 0 });
    const { result, requests } = run(
      "dispatch_config",
      { action: "set", project: "CORE", setting: "architecture-sources/acme/infra", value: "main" },
      () => Response.json(source)
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "PUT /api/v2/projects/CORE/architecture-sources/acme/infra",
    ]);
    expect(JSON.parse(requests[0]?.body ?? "")).toMatchObject({
      branch: "main",
      actor: { kind: "session", id: "session-1" },
    });
    expect(JSON.parse(answered.text)).toEqual(source);
  });

  test("list of a project that has none sends GET and says so", async () => {
    const { result, requests } = run(
      "dispatch_architecture_source",
      { action: "list", project: "CORE" },
      ({ url }) => Response.json(pageOf([], url))
    );

    const answered = await result;

    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "GET /api/v2/projects/CORE/architecture-sources",
    ]);
    expect(answered.text).toBe("CORE has no architecture source.");
    expect(answered.details).toEqual({ project: "CORE", sources: [] });
  });

  // If this test fails because it is brittle, delete it.
  test("list prints each source's commit, components and last error, in the order Dispatch answered", async () => {
    const { result } = run(
      "dispatch_architecture_source",
      { action: "list", project: "CORE" },
      ({ url }) =>
        Response.json(
          pageOf(
            [
              architectureSource(),
              architectureSource({
                repo: "acme/app",
                branch: "release",
                last_commit: "c0ffee",
                last_error: "api.md: duplicate component id",
                components: 1,
              }),
              architectureSource({
                repo: "acme/new",
                last_sync_at: null,
                last_commit: null,
                components: 0,
              }),
            ],
            url
          )
        )
    );

    const answered = await result;

    expect(answered.text).toBe(
      [
        "Architecture sources of CORE:",
        "- acme/infra@main: commit abc1234, 3 components",
        "- acme/app@release: commit c0ffee, 1 component, last error: api.md: duplicate component id",
        "- acme/new@main: no commit imported, 0 components",
      ].join("\n")
    );
    expect(answered.details).toEqual({
      project: "CORE",
      sources: [
        { repo: "acme/infra", branch: "main", commit: "abc1234", error: null, components: 3 },
        {
          repo: "acme/app",
          branch: "release",
          commit: "c0ffee",
          error: "api.md: duplicate component id",
          components: 1,
        },
        { repo: "acme/new", branch: "main", commit: null, error: null, components: 0 },
      ],
    });
  });

  test("config unset sends DELETE with the acting session", async () => {
    const { result, requests } = run(
      "dispatch_config",
      { action: "unset", project: "CORE", setting: "architecture-sources/acme/infra" },
      () => new Response(null, { status: 204 })
    );
    const answered = await result;
    expect(requests.map((call) => `${call.method} ${call.url.pathname}`)).toEqual([
      "DELETE /api/v2/projects/CORE/architecture-sources/acme/infra",
    ]);
    const sent = JSON.parse(requests[0]?.body ?? "") as Record<string, unknown>;
    expect(Object.keys(sent)).toEqual(["actor"]);
    expect(sent["actor"]).toMatchObject({ kind: "session", id: "session-1" });
    expect(JSON.parse(answered.text)).toBeNull();
    expect(answered.details).toEqual({ setting: "architecture-sources/acme/infra", value: null });
  });

  test("invalid config source paths and values are refused before any request", async () => {
    for (const [args, message] of [
      [
        { action: "set", project: "CORE", setting: "architecture-sources/acme", value: "main" },
        "Use architecture-sources/owner/name to name a source.",
      ],
      [
        { action: "unset", project: "CORE", setting: "architecture-sources/acme" },
        "Use architecture-sources/owner/name to name a source.",
      ],
      [
        { action: "set", project: "CORE", setting: "architecture-sources/acme/infra", value: " " },
        "A source branch must not be blank.",
      ],
    ] as const) {
      const { result, requests } = run("dispatch_config", args, () =>
        Response.json(architectureSource())
      );
      await expect(result, JSON.stringify(args)).rejects.toThrow(message);
      expect(requests, JSON.stringify(args)).toEqual([]);
    }
  });

  test("a refusal of add or remove keeps the server's code and status, and prints the code before its message", async () => {
    for (const [args, status, code, error] of [
      [
        {
          action: "set",
          project: "CORE",
          setting: "architecture-sources/acme/infra",
          value: "main",
        },
        409,
        "SOURCE_ACCESS",
        "the GitHub App cannot read acme/infra",
      ],
      [
        { action: "unset", project: "CORE", setting: "architecture-sources/acme/infra" },
        404,
        "SOURCE_NOT_FOUND",
        "no architecture source acme/infra configured for CORE",
      ],
    ] as const) {
      const { result } = run("dispatch_config", args, () =>
        Response.json({ code, error }, { status })
      );

      await expect(result, code).rejects.toMatchObject({
        code,
        status,
        message: `${code}: ${error}`,
      });
    }
  });
});
