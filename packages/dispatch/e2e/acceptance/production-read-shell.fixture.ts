import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Scenario } from "./production-read-evidence";
import { fixtureRegistryEvidence } from "./production-registry.fixture";
import { fixtureRoute, fixtureRouteBytes } from "./production-route.fixture";

const { origin: production, controller } = fixtureRoute;
export const runId = "2ec1e6fd-e4e7-49cf-acbd-46a33fcd3c2d";
export const digest = (bytes: string | Buffer) => createHash("sha256").update(bytes).digest("hex");
const doc = (path: "page" | "cli", artifactId: string, issueKey: string) => ({
  path,
  artifactId,
  issueKey,
  storage: "PENDING",
  texts: {
    A: `${path}-original`,
    B: `${path}-offline`,
    C: `${path}-restored`,
    D: `${path}-socket`,
    E: `${path}-stale-cli`,
  },
  checks: [
    "A stored before delete",
    "B saved offline at count 0",
    "CLI read at count 0",
    "delete surface accepted",
    "deleted text read is 410",
    "restore surface accepted",
    "restored count is 1",
    "second page socket closes with 4410",
    "B is kept",
    "raw socket gets 409 EARLIER_PAGE_REFUSED",
    "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
    "settled text has A and C only",
    "newest version has A and C only",
  ].map((name) => ({ name, passed: true, observed: "fixture" })),
  rawSocket: { status: 409, sent: false, code: "EARLIER_PAGE_REFUSED" },
  writeReceipts: ["1", "2"],
  registry: [
    fixtureRegistryEvidence(
      runId,
      production,
      "SDCHECK-3",
      `${path}-step-1`,
      undefined,
      artifactId
    ),
    fixtureRegistryEvidence(
      runId,
      production,
      "SDCHECK-3",
      `${path}-step-1-second`,
      undefined,
      artifactId
    ),
    fixtureRegistryEvidence(
      runId,
      production,
      "SDCHECK-3",
      `${path}-step-3`,
      undefined,
      artifactId
    ),
  ],
});
const commit = "2".repeat(40);
const image = `sha256:${"2".repeat(64)}`;
export const scenario = JSON.stringify({
  runId,
  startedAt: "2000-01-01T00:00:00.000Z",
  endedAt: "2000-01-01T00:00:01.000Z",
  origin: production,
  mode: "deployment",
  control: "none",
  project: "SDCHECK",
  deployment: {
    health: {
      commit,
      fleet_commit: commit,
      document_delete: "project:SDCHECK",
      fleet_pods: [{ pod: "dispatch-fixture", commit, document_delete: "project:SDCHECK" }],
    },
    releases: {
      s1: { tag: "s1", digest: `sha256:${"1".repeat(64)}` },
      s2: { tag: "s2", digest: image, commit, mergeCommit: commit },
      served: { commit, digest: image },
    },
    kubernetes: {
      context: "fixture",
      replicas: 1,
      pods: [{ name: "dispatch-fixture", phase: "Running", ready: true, digest: image }],
    },
  },
  documents: [
    doc("page", "a0000000-0000-4000-8000-000000000001", "SDCHECK-1"),
    doc("cli", "b0000000-0000-4000-8000-000000000002", "SDCHECK-2"),
  ],
});

export function scenarioAt(origin: string, mode: "test" | "deployment") {
  const held: Scenario = JSON.parse(scenario);
  held.origin = origin;
  held.mode = mode;
  const issue = mode === "test" ? null : "SDCHECK-3";
  for (const document of held.documents) {
    document.registry = [
      fixtureRegistryEvidence(
        runId,
        origin,
        issue,
        `${document.path}-step-1`,
        undefined,
        document.artifactId
      ),
      fixtureRegistryEvidence(
        runId,
        origin,
        issue,
        `${document.path}-step-1-second`,
        undefined,
        document.artifactId
      ),
      fixtureRegistryEvidence(
        runId,
        origin,
        issue,
        `${document.path}-step-3`,
        undefined,
        document.artifactId
      ),
    ];
  }
  return JSON.stringify(held);
}
const src = (name: string) => fileURLToPath(new URL(name, import.meta.url));

export type Env = Record<string, string | undefined>;
type ChildCall = { command: string; args: string[]; at: number; publishedRef?: string };
export function fixture() {
  const directory = mkdtempSync(join(tmpdir(), "production-read-commands-"));
  const roles: string[] = [];
  let holder = "ses_fixture_current";
  let roleLookupCost = 0;
  const envoy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      roles.push(url.pathname);
      if (
        request.method !== "GET" ||
        url.pathname !== `/v1/roles/${controller.role}` ||
        request.headers.get("authorization") !== "Bearer envoy-fixture-token"
      ) {
        return Response.json({ error: "wrong fixture role request" }, { status: 403 });
      }
      if (roleLookupCost > 0) put("clock", String(Number(file("clock")) + roleLookupCost));
      return Response.json({
        role: controller.role,
        holder,
        host: "fixture",
        last_seen: 100,
        state: "live",
        holder_state: "live",
      });
    },
  });
  const put = (name: string, contents: string) =>
    writeFileSync(join(directory, name), contents, { mode: 0o600 });
  const file = (name: string) => readFileSync(join(directory, name), "utf8");
  const clock = join(directory, "clock");
  put("scenario.json", scenario);
  put("route.json", fixtureRouteBytes);
  put("clock", "0");
  put(
    "envoy.json",
    JSON.stringify({ envoy: { url: envoy.url.origin, token: "envoy-fixture-token" } })
  );
  for (const [name, cmd] of [
    [
      "bun",
      `if [ "\${FIXTURE_USE_PRODUCTION_ISSUE:-}" = 1 ]; then
  exec "$FIXTURE_BUN" --no-env-file "$@"
fi
exec "$FIXTURE_BUN" --no-env-file --preload "$FIXTURE_CLOCK" "$@"`,
    ],
    ["dispatch", 'exec "$FIXTURE_BUN" --no-env-file "$FIXTURE_DISPATCH" "$@"'],
  ]) {
    writeFileSync(join(directory, name), `#!/bin/sh\n${cmd}\n`, { mode: 0o700 });
  }
  const env: Env = {
    PATH: `${directory}:/usr/bin:/bin`,
    HOME: directory,
    FIXTURE_BUN: process.execPath,
    FIXTURE_CLOCK: src("production-read-clock.fixture.ts"),
    FIXTURE_DISPATCH: src("production-read-dispatch.fixture.ts"),
    FIXTURE_CLOCK_FILE: clock,
    DISPATCH_URL: production,
    DISPATCH_CHECK_DIR: directory,
    DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: join(directory, "route.json"),
    DISPATCH_CHECK_READ_ISSUE: "SDCHECK-3",
    DISPATCH_PUBLIC_URL: "https://unrelated.example",
    DISPATCH_CHECK_BEARER: "scenario-fixture-bearer",
    DISPATCH_TOKEN: "unrelated-dispatch-token",
    DISPATCH_TOKEN_FILE: join(directory, "unrelated-dispatch-token"),
    DATABASE_URL: "postgres://other-db.example/other",
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: "ses_operator",
    ENVOY_CONFIG_FILE: join(directory, "envoy.json"),
  };
  const start = (command: "request" | "wait", args: string[] = [], override: Env = {}) => {
    put("clock", override.FIXTURE_CLOCK_START_AT ?? "0");
    const reader = ["bash", src(`production-read-${command}.sh`), ...args];
    const argv =
      override.FIXTURE_LIMIT_FILE_SIZE === "1"
        ? [
            "bash",
            "-c",
            'trap "" XFSZ; ulimit -f 4 || exit 99; exec "$@"',
            "fixture-limit",
            ...reader,
          ]
        : reader;
    return Bun.spawn(argv, {
      env: { ...env, ...override },
      stdin:
        override.FIXTURE_PAUSE_WAIT === "1" || override.FIXTURE_PAUSE_CAPTURE_RENAME === "1"
          ? "pipe"
          : "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
  };
  return {
    directory,
    file,
    put,
    roles,
    env,
    start,
    setHolder(id: string) {
      holder = id;
    },
    setRoleLookupCost(ms: number) {
      roleLookupCost = ms;
    },
    calls(): ChildCall[] {
      return existsSync(join(directory, "calls.jsonl"))
        ? file("calls.jsonl")
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line))
        : [];
    },
    async run(command: "request" | "wait", args: string[] = [], override: Env = {}) {
      const child = start(command, args, override);
      const [stdout, stderr, status] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      return {
        status,
        stdout: stdout.trim(),
        stderr: stderr.trim(),
        elapsed: Number(file("clock")),
      };
    },
    close() {
      envoy.stop(true);
      rmSync(directory, { recursive: true });
    },
  };
}

export const slug = `safe-delete-${runId}-1-doc-updates-output-json`;
export const sentSessions = (calls: ChildCall[]) =>
  calls
    .filter(({ command }) => command === "send-to-agent")
    .map(({ args }) => args[args.indexOf("--session") + 1]);
