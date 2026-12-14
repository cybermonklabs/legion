import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { Project } from "@legion/contracts";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import {
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-project-default-repository-live";
// The live-suite target runs a bare bun test, whose 5 s guard cannot hold a cold server build
// or a row's several child CLI processes. These are the other Dispatch live suites' guards.
const ROW_GUARD_MS = 120_000;
const directories = useDispatchCliDirectories();

function projectKey(): string {
  return `R${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
}

function expectSuccess(run: DispatchRun, project: string, stored: string): void {
  const shown = JSON.stringify(run);
  expect(run.code, shown).toBe(0);
  expect(run.stderr, shown).toBe("");
  expect(run.stdout, shown).toContain(project);
  expect(run.stdout, shown).toContain(stored);
}

function expectRefusal(run: DispatchRun, code: number, reason?: string): string {
  const shown = JSON.stringify(run);
  expect(run.code, shown).toBe(code);
  const output = `${run.stderr}${run.stdout}`;
  if (reason !== undefined) expect(output, shown).toContain(reason);
  expect(output, shown).not.toMatch(/^Project /m);
  return output;
}

describe.skipIf(!dispatchStackEnabled)(
  "dispatch project-update against a disposable real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    const options = {
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Spec\n\nA project changes exactly one setting.\n",
      directories,
    };
    const { asPerson, runAs } = dispatchCliLive(options);

    function running(): DispatchStack {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack;
    }

    async function createProject(): Promise<string> {
      const key = projectKey();
      await asPerson("POST", "/api/v1/projects", { key, name: `${key} project` });
      return key;
    }

    async function listedProject(key: string): Promise<Project> {
      const projects = await asPerson<Project[]>("GET", "/api/v1/projects");
      const project = projects.find((entry) => entry.key === key);
      if (project === undefined) throw new Error(`${key} is absent from the project list`);
      return project;
    }

    async function seededProject(): Promise<string> {
      const key = await createProject();
      await asPerson("PUT", `/api/v1/projects/${key}/default-repository`, {
        repo: "acme/widgets",
      });
      await asPerson("PUT", `/api/v1/projects/${key}/proven-sessions`, {});
      expect(await listedProject(key)).toMatchObject({
        default_repo: "acme/widgets",
        proven_sessions: true,
      });
      return key;
    }

    // Comparing whole rows and events catches a refused call that changes another setting,
    // restores its old value, or writes to a project other than the one its flags named.
    function snapshot() {
      return running().readDatabase(async (database) => {
        const projects = await database<{ value: unknown }[]>`
          select to_jsonb(p) as value from projects p order by p.key`;
        const events = await database<{ value: unknown }[]>`
          select to_jsonb(e) as value from events e
          where e.type = 'project.updated' order by e.id`;
        return {
          projects: projects.map(({ value }) => value),
          events: events.map(({ value }) => value),
        };
      });
    }

    beforeAll(async () => {
      stack = await startDispatchStack({ work: directories.stack });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test(
      "the shared deployment credential sets the canonical repository and clears it without changing proven sessions",
      async () => {
        const project = await createProject();
        await asPerson("PUT", `/api/v1/projects/${project}/proven-sessions`, {});

        const set = await runAs(SESSION, "project-update", [
          "--project",
          project,
          "--default-repository",
          "Acme/Widgets.git",
        ]);
        expectSuccess(set, project, "acme/widgets");
        expect(set.stdout).not.toContain("Acme/Widgets.git");
        expect(await listedProject(project)).toMatchObject({
          default_repo: "acme/widgets",
          proven_sessions: true,
        });

        const cleared = await runAs(SESSION, "project-update", [
          "--project",
          project,
          "--clear-default-repository",
        ]);
        expectSuccess(cleared, project, "none");
        const listed = await listedProject(project);
        expect(listed).not.toHaveProperty("default_repo");
        expect(listed.proven_sessions).toBe(true);
      },
      ROW_GUARD_MS
    );

    test(
      "a proven-sessions-only call keeps the stored repository",
      async () => {
        const project = await createProject();
        const set = await runAs(SESSION, "project-update", [
          "--project",
          project,
          "--default-repository",
          "Acme/Widgets.git",
        ]);
        expectSuccess(set, project, "acme/widgets");
        expect((await listedProject(project)).proven_sessions).toBe(false);

        const proven = await runAs(SESSION, "project-update", [
          "--project",
          project,
          "--proven-sessions",
          "on",
        ]);
        expectSuccess(proven, project, "proven sessions on");
        expect(await listedProject(project)).toMatchObject({
          default_repo: "acme/widgets",
          proven_sessions: true,
        });
      },
      ROW_GUARD_MS
    );

    test.each([
      { name: "no setting", flags: [] },
      {
        name: "proven sessions mixed with a repository set",
        flags: ["--proven-sessions", "off", "--default-repository", "other/widgets"],
      },
      {
        name: "proven sessions mixed with a repository clear",
        flags: ["--proven-sessions", "off", "--clear-default-repository"],
      },
    ])(
      "$name is an input refusal with no field or event changes, also in a dry run",
      async ({ flags }) => {
        const project = await seededProject();
        const before = await snapshot();
        for (const mode of [[], ["--dry-run"]]) {
          const run = await runAs(SESSION, "project-update", [
            "--project",
            project,
            ...flags,
            ...mode,
          ]);
          const output = expectRefusal(run, 2);
          expect(output).toMatch(/proven[-_ ]sessions/);
          expect(output).toMatch(/default[-_ ]repository/);
          expect(output).toMatch(/clear|null/);
          expect(await snapshot()).toEqual(before);
        }
      },
      ROW_GUARD_MS
    );

    test(
      "set and clear together retain the parser refusal without a write in either flag order or dry-run mode",
      async () => {
        const project = await seededProject();
        const before = await snapshot();
        for (const flags of [
          ["--default-repository", "other/widgets", "--clear-default-repository"],
          ["--clear-default-repository", "--default-repository", "other/widgets"],
        ]) {
          for (const mode of [[], ["--dry-run"]]) {
            const run = await runAs(SESSION, "project-update", [
              "--project",
              project,
              ...flags,
              ...mode,
            ]);
            expectRefusal(run, 2, "both set default_repository");
            expect(await snapshot()).toEqual(before);
          }
        }
      },
      ROW_GUARD_MS
    );

    test(
      "an invalid repository remains an INVALID_PROJECT server refusal with no mutation",
      async () => {
        const project = await seededProject();
        const before = await snapshot();
        const run = await runAs(SESSION, "project-update", [
          "--project",
          project,
          "--default-repository",
          "acme",
        ]);
        expectRefusal(run, 1, "INVALID_PROJECT");
        expect(await snapshot()).toEqual(before);
      },
      ROW_GUARD_MS
    );

    test(
      "a valid missing project remains a PROJECT_NOT_FOUND refusal for set and clear",
      async () => {
        await seededProject();
        const missing = projectKey();
        const projects = await asPerson<Project[]>("GET", "/api/v1/projects");
        expect(projects.some(({ key }) => key === missing)).toBe(false);
        const before = await snapshot();
        for (const flags of [
          ["--default-repository", "acme/widgets"],
          ["--clear-default-repository"],
        ]) {
          const run = await runAs(SESSION, "project-update", ["--project", missing, ...flags]);
          expectRefusal(run, 1, "PROJECT_NOT_FOUND");
          expect(await snapshot()).toEqual(before);
        }
      },
      ROW_GUARD_MS
    );

    test(
      "a deployment-scope refusal reaches the CLI without success output or a fallback write",
      async () => {
        const project = await seededProject();
        const upstream = running();
        const route = `/api/v1/projects/${project}/default-repository`;
        const writes: { method: string; path: string }[] = [];
        // Only the denial is substituted: a fallback still reaches the real server, and the
        // snapshots catch it. This proves client handling, not the server's authorization rule.
        const proxy = Bun.serve({
          hostname: loopbackHost(),
          port: 0,
          async fetch(request) {
            const url = new URL(request.url);
            if (request.method !== "GET" && request.method !== "HEAD") {
              writes.push({ method: request.method, path: url.pathname });
            }
            if (request.method === "PUT" && url.pathname === route) {
              return Response.json(
                {
                  code: "PROJECT_SCOPE_DEPLOYMENT",
                  error:
                    `this request's credential names project ${project}, and ` +
                    "PUT /api/v1/projects/{key}/default-repository belongs to the deployment rather than to a project",
                },
                { status: 403 }
              );
            }
            return fetch(
              new Request(new URL(`${url.pathname}${url.search}`, upstream.url), request)
            );
          },
        });
        try {
          const { runAs: deniedRunAs } = dispatchCliLive({
            ...options,
            stack: () => ({ ...upstream, url: proxy.url.origin }),
          });
          const before = await snapshot();
          for (const flags of [
            ["--default-repository", "other/widgets"],
            ["--clear-default-repository"],
          ]) {
            writes.length = 0;
            const run = await deniedRunAs(SESSION, "project-update", [
              "--project",
              project,
              ...flags,
            ]);
            expectRefusal(run, 1, "PROJECT_SCOPE_DEPLOYMENT");
            expect(writes).toEqual([{ method: "PUT", path: route }]);
            expect(await snapshot()).toEqual(before);
            expect(await listedProject(project)).toMatchObject({
              default_repo: "acme/widgets",
              proven_sessions: true,
            });
          }
        } finally {
          await proxy.stop(true);
        }
      },
      ROW_GUARD_MS
    );
  }
);
