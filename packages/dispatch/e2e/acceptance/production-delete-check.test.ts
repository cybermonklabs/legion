import { expect, test } from "bun:test";
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { readScenario } from "./production-read-evidence";
import { withoutReadCredentials } from "./production-read-receipt";
import { fixtureRoute, fixtureRouteBytes, writeS2MergeFixture } from "./production-route.fixture";

if (process.env.COMMAND_ONE_FIXTURE) {
  // The subprocess must install its browser mocks before loading the Playwright spec.
  await import("./production-delete-check.fixture");
} else {
  test("production retains a failed scenario without starting the storage phase", () => {
    const failed = runCommand("changed");
    const scenario = readScenario(failed.scenario);
    expect(scenario.mode).toBe("deployment");
    expect(scenario.documents.map(({ path, storage }) => [path, storage])).toEqual([
      ["page", "PENDING"],
      ["cli", "PENDING"],
    ]);
    expect(
      scenario.documents.flatMap(({ path, checks }) =>
        checks.filter(({ passed }) => !passed).map(({ name, observed }) => [path, name, observed])
      )
    ).toEqual([
      [
        "page",
        "restored text exactly matches its pre-delete text",
        "HTTP 200 before delete; HTTP 200 after restore",
      ],
    ]);
    const pageReads = failed.events.filter(
      ({ surface, count }) => surface === "page" && count === 0
    );
    const restored = failed.events.filter(
      ({ surface, action }) => surface === "page" && action === "restored"
    );
    expect(restored).toHaveLength(1);
    expect(restored[0].status).toBe(200);
    expect(pageReads.at(-1)?.status).toBe(200);
    expect(restored[0].markdown).not.toBe(pageReads.at(-1)?.markdown);
    expect(failed.status, failed.output).toBe(2);
    expect(failed.stderr).toContain("page: restored text exactly matches its pre-delete text");
    expect(failed.output).not.toContain("Storage read pending");

    const unchanged = runCommand("unchanged");
    expect(unchanged.requests.slice(0, 2)).toEqual(["GET /healthz", "GET /api/v1/whoami"]);
    expect(unchanged.status, unchanged.output).toBe(4);
    expect(
      unchanged.events
        .map(({ action }) => action)
        .filter(
          (action) =>
            action === "authenticate" || /-step-(1|1-second|3)(-after-auth)?$/u.test(action)
        )
    ).toEqual([
      "page-step-1",
      "authenticate",
      "page-step-1-after-auth",
      "page-step-1-second",
      "authenticate",
      "page-step-1-second-after-auth",
      "page-step-3",
      "authenticate",
      "page-step-3-after-auth",
      "cli-step-1",
      "authenticate",
      "cli-step-1-after-auth",
      "cli-step-1-second",
      "authenticate",
      "cli-step-1-second-after-auth",
      "cli-step-3",
      "authenticate",
      "cli-step-3-after-auth",
    ]);
    expect(
      readScenario(unchanged.scenario).documents.every(({ checks }) =>
        checks.every(({ passed }) => passed)
      )
    ).toBe(true);
  }, 35_000);

  test("staging records an ineligible document as a behavior failure without opening a browser", () => {
    const failed = runCommand("ineligible", { staging: true });
    expect(failed.events).toEqual([
      expect.objectContaining({
        action: "read",
        surface: "page",
        status: 200,
        count: 0,
        eligible: false,
      }),
    ]);
    expect(failed.status, failed.output).toBe(1);
    expect(failed.scenario).toBeUndefined();
    expect(failed.setupError).toBeUndefined();
    expect(failed.smoke).toMatchObject({
      mode: "staging",
      verdict: "FAIL",
      project: "SDCHECK",
      deployment: {
        health: { document_delete: "on" },
        kubernetes: { context: "none", skipped: true },
      },
      documents: [
        { path: "page", issueKey: "SDCHECK-1", storage: "NOT_RUN", checks: [{ passed: false }] },
      ],
      reasons: [expect.stringMatching(/page:.*HTTP 200.*count 0.*document_delete: false/u)],
    });
    expect(failed.smoke.documents[0].checks).toHaveLength(1);

    const unreadable = runCommand("unreadable", { staging: true });
    expect(unreadable.status, unreadable.output).toBe(2);
    expect(unreadable.setupError).toContain("HTTP 404");
    expect(unreadable.scenario).toBeUndefined();
    expect(unreadable.smoke).toBeUndefined();
  }, 35_000);

  test("production forwards UNKNOWN for an empty authenticated pod roster", () => {
    const empty = runCommand("empty-roster");
    expect(empty.status, empty.output).toBe(2);
    expect(empty.stderr).toMatch(/^UNKNOWN: .*no live pods/mu);
    expect(empty.scenario).toBeUndefined();
    expect(empty.smoke).toBeUndefined();
    expect(empty.events).toEqual([]);
    expect(empty.requests).toEqual([]);
  }, 20_000);

  test("production gives UNKNOWN before a document socket when the registry read fails", () => {
    const denied = runCommand("denied-registry");
    expect(denied.status, denied.output).toBe(2);
    expect(denied.stderr).toContain("UNKNOWN: page-step-1: registry fixture denied the SELECT");
    expect(denied.events.some(({ action }) => action === "authenticate")).toBe(false);
    expect(denied.scenario).toBeUndefined();
  });

  test("production accepts a delayed registry receipt when both samples agree", () => {
    const delayed = runCommand("late-registry");
    expect(delayed.status, delayed.output).toBe(4);
    expect(readScenario(delayed.scenario).documents[0].registry?.[0].after).toBeDefined();
  }, 20_000);

  test.each([
    ["changed-registry-pair", "the registry pair changed after authentication"],
    ["missing-registry-sample", "the second registry read returned no receipt"],
  ] as const)(
    "production gives UNKNOWN after authentication with %s",
    (fault, reason) => {
      const refused = runCommand(fault);
      expect(refused.status, refused.output).toBe(2);
      expect(refused.stderr).toContain(`UNKNOWN: page-step-1-after-auth: ${reason}`);
      expect(refused.events.map(({ action }) => action).slice(-3)).toEqual([
        "page-step-1",
        "authenticate",
        "page-step-1-after-auth",
      ]);
      expect(refused.scenario).toBeUndefined();
    },
    20_000
  );

  test("production gives UNKNOWN when the served manifest changes after authentication", () => {
    const refused = runCommand("changed-served-manifest");
    expect(refused.status, refused.output).toBe(2);
    expect(refused.stderr).toContain(
      "UNKNOWN: page-step-1-after-auth: the registry pair changed after authentication"
    );
    expect(refused.events.map(({ action }) => action).slice(-5)).toEqual([
      "serve manifest",
      "page-step-1",
      "authenticate",
      "serve changed manifest",
      "page-step-1-after-auth",
    ]);
    expect(refused.scenario).toBeUndefined();
  }, 20_000);

  test.each([
    ["alternate", /does not match the approved profile/u],
    ["missing", /DISPATCH_CHECK_PRODUCTION_ROUTE_FILE/u],
  ] as const)(
    "production stops before Kubernetes or HTTP with a %s profile",
    (profile, reason) => {
      const refused = runCommand("unchanged", { profile });
      expect(refused.status, refused.output).toBe(2);
      expect(refused.stderr).toMatch(reason);
      expect(refused.scenario).toBeUndefined();
      expect(refused.smoke).toBeUndefined();
      expect(refused.requests).toEqual([]);
      expect(refused.events).toEqual([]);
    },
    20_000
  );
}

interface Observation {
  action: string;
  surface?: string;
  status?: number;
  count?: number;
  markdown?: string;
}

function runCommand(
  fault: string,
  {
    staging = false,
    profile = "approved",
  }: { staging?: boolean; profile?: "approved" | "alternate" | "missing" } = {}
) {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-command-"));
  const bearer = `dsp_${"z".repeat(43)}`;
  const s2Digest = `sha256:${"2".repeat(64)}`;
  const kubePrefix = "--context fixture-production --namespace dispatch";
  const kubeCalls = [
    `${kubePrefix} auth whoami -o json`,
    `${kubePrefix} get deployment dispatch -o json`,
    `${kubePrefix} get pods -l app=dispatch -o json`,
  ];
  const launcher = (name: string, script: string) =>
    writeFileSync(join(directory, name), `#!/bin/sh\n${script}`, { mode: 0o700 });
  const read = (file: string) =>
    existsSync(join(directory, file)) ? readFileSync(join(directory, file), "utf8") : undefined;
  const json = (file: string) => {
    const text = read(file);
    return text === undefined ? undefined : JSON.parse(text);
  };
  try {
    const git = (...args: string[]) =>
      execFileSync("git", args, {
        cwd: directory,
        env: withoutReadCredentials(process.env),
        encoding: "utf8",
      }).trim();
    git("init", "-q");
    git(
      "-c",
      "user.name=Release Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "commit",
      "--allow-empty",
      "-qm",
      "S2 merge and release"
    );
    const releaseCommit = git("rev-parse", "HEAD");
    writeS2MergeFixture(directory, releaseCommit);
    const routeFile = join(directory, "production-route.json");
    if (!staging && profile !== "missing") {
      writeFileSync(
        routeFile,
        profile === "alternate"
          ? fixtureRouteBytes.replace("fixture-read-box", "fixture-other-box")
          : fixtureRouteBytes,
        { mode: 0o600 }
      );
    }
    launcher(
      "bun",
      `
if [ "\${4:-}" = playwright ]; then
  exec "$FIXTURE_BUN" --no-env-file test "$FIXTURE_TEST" > "$DISPATCH_CHECK_DIR/playwright.log" 2>&1
fi
if [ "\${1:-}" = --no-env-file ] && [ "\${2:-}" = -e ]; then
  exec "$FIXTURE_BUN" "$@"
fi
exit 99
`
    );
    launcher(
      "kubectl",
      `
printf '%s\\n' "$*" >> "$DISPATCH_CHECK_DIR/kube-calls"
case "$*" in
  '${kubeCalls[0]}') echo '{"status":{"userInfo":{"username":"fixture-kube-reader@example.invalid"}}}' ;;
  '${kubeCalls[1]}') echo '{"spec":{"replicas":1}}' ;;
  '${kubeCalls[2]}')
    if [ "$COMMAND_ONE_FIXTURE" = empty-roster ]; then
      echo '{"items":[]}'
    else
      echo '{"items":[{"metadata":{"name":"safe-delete-0"},"status":{"phase":"Running","containerStatuses":[{"name":"envoy-dispatch","imageID":"${s2Digest}","ready":true}]}}]}'
    fi ;;
  *) exit 99 ;;
esac
`
    );
    for (const command of ["psql", "dispatch"]) {
      launcher(command, 'touch "$DISPATCH_CHECK_DIR/unexpected-command"\nexit 99\n');
    }
    const result = spawnSync(
      "/bin/bash",
      [fileURLToPath(new URL("./production-delete-check.sh", import.meta.url))],
      {
        env: {
          PATH: `${directory}:/usr/bin:/bin`,
          HOME: directory,
          TMPDIR: directory,
          DISPATCH_URL: fixtureRoute.origin,
          DISPATCH_CHECK_MODE: "deployment",
          DISPATCH_CHECK_DIR: directory,
          DISPATCH_CHECK_PROJECT: "SDCHECK",
          DISPATCH_SESSION_ID: "fixture-agent",
          DISPATCH_CHECK_BEARER: bearer,
          DISPATCH_CHECK_S1_TAG: "fixture-s1",
          DISPATCH_CHECK_S2_TAG: "fixture-s2",
          DISPATCH_CHECK_S1_DIGEST: `sha256:${"1".repeat(64)}`,
          DISPATCH_CHECK_S2_DIGEST: s2Digest,
          DISPATCH_CHECK_S2_COMMIT: releaseCommit,
          DISPATCH_CHECK_S2_MERGE_COMMIT: releaseCommit,
          GIT_DIR: join(directory, ".git"),
          ...(staging
            ? { DISPATCH_CHECK_KUBE_CONTEXT: "none", DISPATCH_CHECK_OTHER_PROJECT: "OTHER" }
            : {}),
          ...(profile === "missing" ? {} : { DISPATCH_CHECK_PRODUCTION_ROUTE_FILE: routeFile }),
          COMMAND_ONE_FIXTURE: fault,
          FIXTURE_BUN: process.execPath,
          FIXTURE_TEST: import.meta.path,
        },
        encoding: "utf8",
        timeout: 15_000,
      }
    );
    if (result.error) throw result.error;
    const output = result.stdout + result.stderr + (read("playwright.log") ?? "");
    const written = [
      "scenario.json",
      "staging-smoke.json",
      "scenario-error.txt",
      "fixture-observations.json",
    ];
    if ([output, ...written.map(read)].some((text) => text?.includes(bearer))) {
      throw new Error("Command 1 leaked the fixture credential");
    }
    expect(read("kube-calls")?.trimEnd().split("\n") ?? [], output).toEqual(
      !staging && profile === "approved" ? kubeCalls : []
    );
    for (const file of [
      "unexpected-command",
      "read-request.json",
      "doc-updates-read.sql",
      "final.json",
    ]) {
      expect(existsSync(join(directory, file))).toBe(false);
    }
    const { events, requests } = json("fixture-observations.json") as {
      events: Observation[];
      requests: string[];
    };
    return {
      status: result.status,
      stderr: result.stderr,
      output,
      scenario: json("scenario.json"),
      smoke: json("staging-smoke.json"),
      setupError: read("scenario-error.txt"),
      events,
      requests,
    };
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}
