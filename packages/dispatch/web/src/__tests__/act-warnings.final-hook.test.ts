import { expect, test } from "bun:test";

import { readFileSync } from "node:fs";

import { join } from "node:path";

/** `packages/dispatch`, where the suite's own command runs, so the child reads whatever
 *  `bunfig.toml` that directory holds. */
const PACKAGE_DIR = join(import.meta.dir, "..", "..", "..");

/** The `test:web` script's words after its leading `bun`: the preloads and flags of every run. */
function suiteArguments(): string[] {
  const manifest = JSON.parse(readFileSync(join(PACKAGE_DIR, "package.json"), "utf8")) as {
    scripts: { "test:web": string };
  };
  const [runner, ...args] = manifest.scripts["test:web"].split(" ");
  expect(runner).toBe("bun");
  return args;
}

/** What a fixture's child left: its exit code and all it wrote to stderr. */
interface ChildRun {
  exitCode: number;
  output: string;
}

/** The counts a child's summary prints, as the text it prints them in. */
interface SummaryCounts {
  fail: string;
  pass: string;
}

// Half the 60 s `test:web` gives a row, so a child that hangs is killed while its row still runs,
// and the row fails on what the child printed rather than on a bare timeout. Bun kills it with
// SIGTERM, and `exited` then gives 143 (measured on Bun 1.4.4).
const CHILD_DEADLINE_MS = 30_000;

/**
 * Runs one fixture of this directory in a child `bun test` built from the `test:web` script: the
 * real `setup.ts` against the messages React really prints. Bun runs a file whose name matches no
 * test pattern only when its path starts with `./`. The child's output is read, not printed, so
 * this file's own log holds none of React's act text.
 */
async function runFixture(fixture: string): Promise<ChildRun> {
  // FORCE_COLOR would make Bun write `✗` where a failed row reads `(fail)`, and NO_COLOR keeps the
  // lines free of colour codes.
  const { FORCE_COLOR: _forced, ...inherited } = process.env;
  const child = Bun.spawn(
    [process.execPath, ...suiteArguments(), `./web/src/__tests__/${fixture}`],
    {
      cwd: PACKAGE_DIR,
      env: { ...inherited, NO_COLOR: "1" },
      stderr: "pipe",
      stdout: "ignore",
      timeout: CHILD_DEADLINE_MS,
    }
  );
  // Bun writes the rows, their errors and the summary to stderr; stdout holds only its banner, so
  // it is not read.
  const [output, exitCode] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  return { exitCode, output };
}

/** Expects the child to have exited 1 with these counts, and prints all it wrote when not. */
function expectFailedSummary(run: ChildRun, counts: SummaryCounts): void {
  const summary = {
    exitCode: run.exitCode,
    fail: /^ *(\d+) fail$/m.exec(run.output)?.[1],
    pass: /^ *(\d+) pass$/m.exec(run.output)?.[1],
  };
  expect(summary, `the child exited ${run.exitCode} and wrote:\n${run.output}`).toEqual({
    exitCode: 1,
    ...counts,
  });
}

/** A row's name in its `(fail)` line, without the time Bun prints after it. */
const FAILED_ROW = /^\(fail\) (.+?)(?: \[[^\]]*\])?$/;

/**
 * Each failed row's report by the row's name: the lines from the last one starting `error: ` above
 * the row's `(fail)` line down to that line. The rows are read by name, since the run may order
 * them at random. A line starting `error: ` restarts the report and a `(fail)` line ends it, after
 * which nothing is kept until the next `error: ` line, so one row cannot be read with another's
 * message; the `(pass)` line Bun prints for a passing row when AGENT and CLAUDECODE are unset needs
 * no reset of its own, since every report restarts at its own `error: ` line. A line must start
 * with `error: `: in CI Bun also prints a `::error ...` line whose title holds `error: ` too,
 * between the message and the `(fail)` line.
 */
function failedRows(output: string): Map<string, string> {
  const reports = new Map<string, string>();
  let report: string[] = [];
  for (const line of output.split("\n")) {
    if (line.startsWith("error: ")) report = [line];
    else if (report.length > 0) report.push(line);
    const failed = FAILED_ROW.exec(line);
    if (failed !== null) {
      reports.set(failed[1], report.join("\n"));
      report = [];
    }
  }
  return reports;
}

// The preload's last `afterEach`, which runs the network report and then the act check after every
// reset and restore above it. Each of the fixture's two leaking rows makes a request nothing
// answers, draws an act message while `console.error` is quiet, and leaves that spy, a fake clock
// and a `<Timestamp>` tick armed on it; each must fail with one report naming both, and every row
// must start clean, which the fixture's `afterAll` checks. With the two checks in two hooks, the
// network report's throw skips the act check, and the act message fails a later row or the file
// instead; with the network report registered early, its throw also skips every reset and restore
// after it, and the next row starts on the fake clock the leaking row left, which that `afterAll`
// reports as one more failed row, named `(unnamed)`.
test("the preload's last afterEach fails a row on its request and its act message at once, after every reset", async () => {
  const run = await runFixture("act-rule-final-hook.fixture.tsx");
  expectFailedSummary(run, { fail: "2", pass: "1" });
  const failed = failedRows(run.output);
  const leaking = "rows that leave everything the preload puts back";
  const reports = {
    [`${leaking} > another fails on its request and its act message in one report`]: {
      component: "CountAnotherRowLeaves",
      request: "GET /api/v1/nothing-answers/another",
    },
    [`${leaking} > one fails on its request and its act message in one report`]: {
      component: "CountOneRowLeaves",
      request: "GET /api/v1/nothing-answers/one",
    },
  };
  // Neither `(unnamed)` nor the row that leaves nothing: every row started clean, and that row
  // passed.
  expect([...failed.keys()].sort()).toEqual(Object.keys(reports).sort());
  for (const [name, { component, request }] of Object.entries(reports)) {
    expect(failed.get(name)).toContain(
      `error: requests reached the network, answered by nothing: ${request}\n` +
        "React printed 1 act message(s) in or before this row:\n" +
        `  update outside act in ${component}`
    );
  }
});
