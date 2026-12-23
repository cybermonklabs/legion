import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const PACKAGE_DIR = join(import.meta.dir, "..", "..", "..");

const NOT_CONFIGURED = "not configured to support act(";
const NOT_WRAPPED = "not wrapped in act(";
const WITHOUT_AWAIT = "You called act(async () => ...) without await";
const OVERLAPPING = "overlapping act() calls";
const SUSPENDED = "suspended inside an `act` scope";

function suiteArguments(): string[] {
  const manifest = JSON.parse(readFileSync(join(PACKAGE_DIR, "package.json"), "utf8")) as {
    scripts: { "test:web": string };
  };
  const [runner, ...args] = manifest.scripts["test:web"].split(" ");
  expect(runner).toBe("bun");
  return args;
}

interface ChildRun {
  exitCode: number;
  output: string;
}

interface SummaryCounts {
  fail: string;
  pass: string;
}

const CHILD_DEADLINE_MS = 30_000;

async function runFixture(fixture: string): Promise<ChildRun> {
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
  const [output, exitCode] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  return { exitCode, output };
}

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

const FAILED_ROW = /^\(fail\) (.+?)(?: \[[^\]]*\])?$/;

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

function occurrences(output: string, text: string): number {
  return output.split(text).length - 1;
}

test("the act rule fails each row React printed an act message in, and the file after its last row", async () => {
  const run = await runFixture("act-rule.fixture.tsx");
  expectFailedSummary(run, { fail: "4", pass: "1" });
  const failed = failedRows(run.output);
  expect([...failed.keys()].sort()).toEqual([
    "(unnamed)",
    "a state set outside act fails its row",
    "a state set outside act fails its row while console.error is quiet",
    "an act inside a waitFor callback fails its row",
  ]);
  const outside = failed.get("a state set outside act fails its row");
  expect(outside).toContain("error: React printed 1 act message(s) in or before this row:");
  expect(outside).toContain("update outside act in CountSetOutsideAct");
  const quiet = failed.get("a state set outside act fails its row while console.error is quiet");
  expect(quiet).toContain("error: React printed 1 act message(s) in or before this row:");
  expect(quiet).toContain("update outside act in CountSetWhileQuiet");
  const inWaitFor = failed.get("an act inside a waitFor callback fails its row");
  expect(inWaitFor).toContain("error: React printed 1 act message(s) in or before this row:");
  expect(inWaitFor).toContain("act environment off");
  const afterLastRow = failed.get("(unnamed)");
  expect(afterLastRow).toContain(
    "error: React printed 1 act message(s) in or after this file's last row:"
  );
  expect(afterLastRow).toContain("update outside act in LateTimerCount");
  expect({
    notConfigured: occurrences(run.output, NOT_CONFIGURED),
    notWrapped: occurrences(run.output, NOT_WRAPPED),
  }).toEqual({ notConfigured: 1, notWrapped: 2 });
});

test("the act rule fails the row that left an async act unawaited", async () => {
  const run = await runFixture("act-rule-unawaited-act.fixture.tsx");
  expectFailedSummary(run, { fail: "1", pass: "0" });
  const failed = failedRows(run.output);
  expect([...failed.keys()]).toEqual(["an async act nothing awaits fails its row"]);
  expect(failed.get("an async act nothing awaits fails its row")).toContain(
    "error: React printed 1 act message(s) in or before this row:\n  unawaited async act"
  );
  expect(occurrences(run.output, WITHOUT_AWAIT)).toBe(1);
});

test("the act rule fails the row whose async acts overlapped", async () => {
  const run = await runFixture("act-rule-overlapping-act.fixture.tsx");
  expectFailedSummary(run, { fail: "1", pass: "0" });
  const failed = failedRows(run.output);
  expect([...failed.keys()]).toEqual(["two async acts that end out of order fail their row"]);
  expect(failed.get("two async acts that end out of order fail their row")).toContain(
    "error: React printed 2 act message(s) in or before this row:\n  overlapping act"
  );
  expect(occurrences(run.output, OVERLAPPING)).toBe(2);
});

test("the act rule fails the row whose component suspended inside an unawaited act", async () => {
  const run = await runFixture("act-rule-unawaited-suspense.fixture.tsx");
  expectFailedSummary(run, { fail: "1", pass: "0" });
  const failed = failedRows(run.output);
  expect([...failed.keys()]).toEqual([
    "a component that suspends inside an act nothing awaits fails its row",
  ]);
  expect(
    failed.get("a component that suspends inside an act nothing awaits fails its row")
  ).toContain("error: React printed 1 act message(s) in or before this row:\n  unawaited suspense");
  expect(occurrences(run.output, SUSPENDED)).toBe(1);
});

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
  expect([...failed.keys()].sort()).toEqual(Object.keys(reports).sort());
  for (const [name, { component, request }] of Object.entries(reports)) {
    expect(failed.get(name)).toContain(
      `error: requests reached the network, answered by nothing: ${request}\n` +
        "React printed 1 act message(s) in or before this row:\n" +
        `  update outside act in ${component}`
    );
  }
});
