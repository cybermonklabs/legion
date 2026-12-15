/** `e2e/acceptance/restricted-sweep.sh` and `e2e/acceptance/anonymous-census.sh` against a real
 *  Dispatch: one stack of the e2e harness seeded with the sight gate's fixture
 *  (`restricted-sweep-stack.ts`, which this file runs as one bounded child), each row the
 *  instrument's check of itself:
 *  - as `restricted`, a restricted member SEEN's list names, the sweep of HIDDEN passes, with every
 *    GET row of the stack's two route indexes judged and rows that could have failed;
 *  - as `outsider`, a full member neither list names, the same;
 *  - split into fills, a writer and a runner with `restricted`'s cookie alone, the runner passes,
 *    and a write the writer saw delivered falls inside its live window;
 *  - for a project the full member finds nothing of, the run is UNKNOWN, never PASS;
 *  - the census of the server's mounts and public rows, asked with no credential, passes.
 *  Each PASS holds only while the server keeps HIDDEN from its viewer, so a build whose routes
 *  skip the sight gate (`server.go`'s `routeHandler` without `holdToSight`) fails the first two,
 *  naming a route.
 *
 *  WHY THE STACK ROWS ARE SKIPPED WITHOUT THEIR INPUTS. They start a Postgres, a Dispatch server
 *  and the fakes, which needs DISPATCH_E2E_PG_IMAGE or DISPATCH_E2E_PG_BIN
 *  (`e2e/harness-postgres.ts`), and a built server, DISPATCH_E2E_SERVER_BIN, whose own
 *  `project-owner` and `mounted-paths` the seed and the census read. The harness lane has none of
 *  them, so they are skipped there and say so. `//packages/dispatch:e2e_restricted_sweep` names
 *  them all and sets DISPATCH_REQUIRE_SWEEP_STACK=1, under which a missing one fails this file. */

import { describe, expect, test } from "bun:test";
import { tmpdir } from "node:os";
import { hostTool } from "@legion/test-fixtures/host-tools";

import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  dispatchPackage,
  empty,
  printedRuns,
  type ScriptRun,
  type StackRuns,
  writesInside,
} from "./restricted-sweep-stack";

// The join of a writer's writes with a runner's live window, which the split's row reads: a write
// counts only where both its times are a UTC second as the writer prints one and
// W0 < began <= ended < W1. Compared as text, a stamp of another shape (`9999`, `0000`) sorts
// after W0 and before W1, and a write that began after W1 but ended inside the window, which only
// a clock stepped back could print, would count.
test("a writer's write counts inside a live window only with both times well-formed and in order inside it", () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const message = "22222222-2222-4222-8222-222222222222";
  const [w0, w1] = ["2026-11-21T10:00:00Z", "2026-11-21T10:00:15Z"];
  const line = (began: string, ended: string, state = "delivered") =>
    `write ${began} ${ended} ${comment} ${message} ${state}`;
  const inside = line("2026-11-21T10:00:01Z", "2026-11-21T10:00:02Z");
  const writes = [
    inside,
    line("9999", "0000"),
    line("2026-11-21T10:00:20Z", "2026-11-21T10:00:05Z"),
    line("2026-11-21T10:00:00Z", "2026-11-21T10:00:02Z"),
    line("2026-11-21T10:00:01Z", "2026-11-21T10:00:15Z"),
    line("2026-11-21T10:00:01Z", "2026-11-21T10:00:02Z", "not delivered"),
  ];
  expect(writesInside(writes.join("\n"), w0, w1)).toEqual([inside]);
  expect(writesInside(writes.slice(1).join("\n"), w0, w1)).toEqual([]);
  expect(writesInside(inside, "0000", w1)).toEqual([]);
});

const pgProvider = ["DISPATCH_E2E_PG_IMAGE", "DISPATCH_E2E_PG_BIN"].filter(
  (name) => (process.env[name] ?? "").trim() !== ""
);
const missing = [
  ...(pgProvider.length === 0
    ? ["DISPATCH_E2E_PG_IMAGE or DISPATCH_E2E_PG_BIN, naming a Postgres for the stack"]
    : []),
  ...((process.env.DISPATCH_E2E_SERVER_BIN ?? "") === ""
    ? ["DISPATCH_E2E_SERVER_BIN, a built envoy-dispatch"]
    : []),
  ...["bash", "curl", "jq", "psql", "python3"]
    .filter((tool) => hostTool(tool) === null)
    .map((tool) => `${tool} on PATH`),
];
const withoutStack = missing.length > 0;
if (withoutStack && process.env.DISPATCH_REQUIRE_SWEEP_STACK === "1") {
  throw new Error(
    `DISPATCH_REQUIRE_SWEEP_STACK=1, and the rows of ${import.meta.path} that run the sweep ` +
      `against a stack cannot run: this run does not have ${missing.join("; ")}.`
  );
}
if (withoutStack) {
  console.warn(
    `Skipped the rows of ${import.meta.path} that run the sweep against a stack. This run does ` +
      `not have: ${missing.join("; ")}.`
  );
}

/** The variables the stack child reads, each where this run sets it, and nothing else of this
 *  process's environment: a DATABASE_URL of the caller's would make the pool seed that database
 *  rather than start one of its own. */
const stackInputs = [
  ...pgProvider,
  "DISPATCH_E2E_PG_CONNECTIONS",
  "DISPATCH_E2E_SERVER_BIN",
  "DISPATCH_E2E_WEB_DIST",
  "DISPATCH_E2E_BROKER_BIN_DIR",
  "DISPATCH_E2E_ISSUER_BIN",
];

let started: Promise<StackRuns> | undefined;
/** The stack child's runs, started the first time a row asks. */
function stack(): Promise<StackRuns> {
  started ??= (async () => {
    const { code, named, stderr, stdout } = await runBounded({
      argv: [process.execPath, "e2e/__tests__/restricted-sweep-stack.ts"],
      bound: "sweepStack",
      cwd: dispatchPackage,
      env: {
        HOME: process.env.HOME ?? "",
        PATH: process.env.PATH ?? "",
        TMPDIR: tmpdir(),
        ...Object.fromEntries(
          stackInputs
            .filter((name) => (process.env[name] ?? "") !== "")
            .map((name) => [name, process.env[name]])
        ),
      },
      from: import.meta.url,
    });
    if (code !== 0) throw new Error(`${named} exited ${code}:\n${stderr.slice(-12_000)}`);
    const line = stdout.trim().split("\n").at(-1) ?? "";
    const runs = printedRuns(line);
    if (runs === undefined) {
      throw new Error(`${named} printed no runs as its last line: ${line.slice(0, 2000)}`);
    }
    return runs;
  })();
  return started;
}

/** The lines of a run that start with `first`. */
function linesOf(stdout: string, first: string): string[] {
  return stdout.split("\n").filter((line) => line.startsWith(first));
}

/** A run's last line, its verdict. */
function verdict(run: ScriptRun | undefined): string {
  return run?.stdout.trimEnd().split("\n").at(-1) ?? "";
}

/** What a failed assertion on `run` prints: its exit, its verdict, every line that failed or
 *  proved nothing, and the end of its stderr, which is how a red run names the route and the
 *  base it ran on. */
function said(run: ScriptRun | undefined): string {
  if (run === undefined) return "the run never started";
  const judged = run.stdout
    .split("\n")
    .filter((line) => /^(FAIL|UNKNOWN|not filled)/.test(line))
    .slice(0, 80);
  return [
    `exit ${run.code}, verdict: ${verdict(run)}`,
    ...judged,
    `stderr: ${run.stderr.slice(-2000)}`,
  ].join("\n");
}

/** Holds a one-process run of HIDDEN to PASS: exit 0, no line that failed or proved nothing,
 *  every GET row of the stack's indexes swept and judged under its own label, and at least one
 *  row that could have failed. */
function holdsPass(run: ScriptRun, getRows: readonly string[]): void {
  expect(verdict(run), said(run)).toStartWith("PASS: ");
  expect(run.code, said(run)).toBe(0);
  expect(linesOf(run.stdout, "FAIL"), said(run)).toEqual([]);
  expect(linesOf(run.stdout, "UNKNOWN"), said(run)).toEqual([]);
  expect(linesOf(run.stdout, "not filled"), said(run)).toEqual([]);
  const swept =
    /^swept {3}(\d+) GET rows: (\d+) calls judged, (\d+) can fail, (\d+) blind, (\d+) not filled;/m.exec(
      run.stdout
    );
  expect(swept, said(run)).not.toBeNull();
  expect(Number(swept?.[1]), said(run)).toBe(getRows.length);
  expect(Number(swept?.[3]), said(run)).toBeGreaterThan(0);
  expect(Number(swept?.[5]), said(run)).toBe(0);
  // A label ends at `:` or at ` (`, where a row names which of its objects it read, so the label
  // of `GET /x/{id}` is not found in a line of `GET /x/{id}/y`.
  const unjudged = getRows.filter(
    (row) => !run.stdout.includes(`\nok      ${row}:`) && !run.stdout.includes(`\nok      ${row} (`)
  );
  expect(unjudged, said(run)).toEqual([]);
}

describe.skipIf(withoutStack)("against a stack seeded with the sight fixture", () => {
  test(
    "as a restricted member SEEN's list names, the sweep of HIDDEN passes, every GET row judged, with rows that could fail",
    async () => {
      const { getRows, restricted } = await stack();
      holdsPass(restricted, getRows);
    },
    rowLimit("sweepStack")
  );

  test(
    "as a full member neither list names, the sweep of HIDDEN passes, every GET row judged, with rows that could fail",
    async () => {
      const { getRows, outsiderFull } = await stack();
      holdsPass(outsiderFull, getRows);
    },
    rowLimit("sweepStack")
  );

  // The split, as the outside acceptance runs it: the fills written where the full member's
  // credential is, a runner with the viewer's cookie alone, and a writer beside it, stopped by its
  // pid once the runner ends. The runner's live check holds only once a write the writer saw
  // delivered falls strictly inside the window the runner read, which this row joins as the
  // acceptance's tailnet leg does.
  test(
    "split into fills and a runner with no full member's credential, the run passes, and a delivered write falls inside its window",
    async () => {
      const { fills, runner, writer } = (await stack()).split;
      expect(verdict(fills), said(fills)).toStartWith("FILLS: ");
      expect(fills.code, said(fills)).toBe(0);
      expect(verdict(runner), said(runner)).toStartWith("PASS: ");
      expect(runner?.code, said(runner)).toBe(0);
      const runnerOut = runner?.stdout ?? "";
      expect(linesOf(runnerOut, "UNKNOWN"), said(runner)).toEqual([]);
      expect(linesOf(runnerOut, "not filled"), said(runner)).toEqual([]);
      const window = /^live window (\S+) (\S+)$/m.exec(runnerOut);
      expect(window, said(runner)).not.toBeNull();
      // Each write is a comment and a direct message, delivered once the full member's own feed
      // was sent both; a write that was not delivered is no control, so every one must be.
      const writes = linesOf(writer?.stdout ?? "", "write ");
      expect(writes.length, said(writer)).toBeGreaterThan(0);
      expect(
        writes.filter((line) => !line.endsWith(" delivered")),
        said(writer)
      ).toEqual([]);
      const inside = writesInside(writer?.stdout ?? "", window?.[1] ?? "", window?.[2] ?? "");
      expect(
        inside.length,
        `${said(writer)}\nwindow ${window?.[1]} ${window?.[2]}`
      ).toBeGreaterThan(0);
    },
    rowLimit("sweepStack")
  );

  test(
    "for a project the full member finds nothing of, the run is UNKNOWN, never PASS",
    async () => {
      const run = (await stack()).empty;
      expect(verdict(run), said(run)).toStartWith("UNKNOWN: ");
      expect(verdict(run), said(run)).toContain(empty);
      expect(run.code, said(run)).toBe(2);
    },
    rowLimit("sweepStack")
  );

  test(
    "the census of the server's mounts and public rows, asked with no credential, passes",
    async () => {
      const run = (await stack()).census;
      expect(verdict(run), said(run)).toStartWith("PASS: ");
      expect(run.code, said(run)).toBe(0);
      expect(linesOf(run.stdout, "FAIL"), said(run)).toEqual([]);
    },
    rowLimit("sweepStack")
  );
});
