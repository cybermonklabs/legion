/** e2e/tools/unit-repeat.ts on the junit files real Bun writes (INFRA-1511).
 *
 *  Each row writes tiny test files into a directory of its own and runs Bun over them there,
 *  with `process.execPath`, an explicit `--seed`, `--rerun-each` and Bun's junit reporter. Then
 *  it hands what Bun left behind to the tool's pure functions. The directory is outside
 *  packages/dispatch, so the package's bunfig.toml does not reach that run. HOME is the same
 *  directory, so no global bunfig of the host reaches it either. Other rows run the tool itself
 *  there instead: on an `--out` the tool must refuse before it starts Bun, and on copies of the
 *  package whose rows never end, which the tool is stopped on, or whose worker or Bun's test
 *  process is killed, or whose step GitHub's runner cancels, or whose one file's runs cannot end
 *  by the deadline the tool is given, and one whose runs can. unit-repeat-budgets.test.ts holds
 *  the budgets of .github/workflows/dispatch-unit-repeat.yaml to the measurements beside them.
 *
 *  On each rerun Bun 1.4.4 runs the test file's own top-level code again, so a counter declared
 *  there starts again at 0. A module the file imports keeps its state between reruns (measured
 *  for INFRA-1511's plan), and so does `globalThis`. Each scratch file here is a single file with
 *  no module of its own to import, so a row that must fail on a later run counts its runs on
 *  `globalThis`.
 *
 *  Each row says which lie of a weekly result it catches.
 */

import { expect, test } from "bun:test";
import {
  appendFileSync,
  chmodSync,
  copyFileSync,
  mkdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
// The projection and its reader are read through the namespace, so that against a tool without
// them each row that calls them fails by itself, and the file's other rows still run.
import * as unitRepeat from "../tools/unit-repeat";
import {
  annotations,
  diedFiles,
  junitAt,
  type LaneRun,
  markdown,
  type Overrun,
  parseArguments,
  type Report,
  type RowlessKind,
  runningFiles,
  type Stop,
  summarise,
} from "../tools/unit-repeat";
import { rowLimit, runBounded } from "./bounded-subprocess";

const scratch = temporaryDirectories("unit-repeat");

const tool = fileURLToPath(new URL("../tools/unit-repeat.ts", import.meta.url));

const SEED = 4242;

/** Passes its first run and fails every later one. */
const failsAfterFirstRun = `import { describe, expect, test } from "bun:test";

const counter = globalThis as { flakyRuns?: number };

describe("outer", () => {
  test("fails after its first run", () => {
    counter.flakyRuns = (counter.flakyRuns ?? 0) + 1;
    expect(counter.flakyRuns).toBe(1);
  });
  test("passes", () => {});
});
`;

const passes = `import { test } from "bun:test";

test("passes one", () => {});
test("passes two", () => {});
test.skip("is skipped", () => {});
`;

interface Spawned {
  readonly code: number;
  readonly output: string;
}

/** Runs Bun in `directory` with `args`, a bounded child under the short bound, the bound of one
 *  command that starts nothing: a `bun test` over a few tiny files, with no `--parallel`, runs in
 *  one process and takes a fraction of a second. */
async function spawnBun(
  directory: string,
  args: readonly string[],
  environment: Readonly<Record<string, string>> = {}
): Promise<Spawned> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, ...args],
    bound: "short",
    cwd: directory,
    env: { HOME: directory, PATH: process.env.PATH ?? "", TMPDIR: tmpdir(), ...environment },
    from: import.meta.url,
  });
  return { code, output: `${stdout}${stderr}` };
}

/** Writes `files` into a fresh directory and runs `bun test` there as a lane run would. */
async function laneRun(
  files: Readonly<Record<string, string>>,
  reruns = 3,
  environment: Readonly<Record<string, string>> = {}
): Promise<LaneRun> {
  const directory = scratch();
  for (const [name, text] of Object.entries(files)) await Bun.write(join(directory, name), text);
  const junit = join(directory, "junit.xml");
  const started = performance.now();
  const { code, output } = await spawnBun(
    directory,
    [
      "test",
      `--seed=${SEED}`,
      `--rerun-each=${reruns}`,
      "--reporter=junit",
      `--reporter-outfile=${junit}`,
    ],
    environment
  );
  return {
    lane: "harness",
    target: "e2e/__tests__",
    seed: SEED,
    reruns,
    wallMs: performance.now() - started,
    exitCode: code,
    signal: null,
    junit: junitAt(junit),
    log: output,
    environment,
    // Bun runs here without runLane, which is what reads /proc/meminfo, so there is no reading.
    memory: [],
    stop: null,
    early: null,
  };
}

function kinds(report: Report): RowlessKind[] {
  return report.rowlessFailures.map((failure) => failure.kind);
}

test(
  "a row that fails only on its reruns is named with its count, the seed and its command",
  async () => {
    // The lie: a row that fails 2 of 3 runs goes unnamed, or is named without the seed and the
    // rerun that bring it back, so no one can reproduce it. The run carries GitHub's variables,
    // so Bun writes the `<properties>` it writes in the weekly job.
    const github = {
      GITHUB_ACTIONS: "true",
      GITHUB_EVENT_NAME: "schedule",
      GITHUB_REPOSITORY: "cybermonklabs/legion",
      GITHUB_RUN_ATTEMPT: "1",
      GITHUB_RUN_ID: "77",
      GITHUB_SERVER_URL: "https://github.com",
      GITHUB_SHA: "0123abcd",
    };
    const run = await laneRun(
      { "flaky.test.ts": failsAfterFirstRun, "steady.test.ts": passes },
      3,
      github
    );
    expect("text" in run.junit && run.junit.text.includes("<properties>")).toBe(true);
    const report = summarise(run);
    const reproduce = `bun run test:harness flaky.test.ts --seed=${SEED} --rerun-each=2`;
    expect(report.failingRows).toEqual([
      {
        file: "flaky.test.ts",
        name: "outer > fails after its first run",
        fails: 2,
        runs: 3,
        firstFailedRun: 2,
        message: expect.stringContaining("Received: 2"),
        reproduce,
      },
    ]);
    // Two files; two rows and three rows, one of them skipped. Each ran three times.
    expect(report.oneRun).toEqual({ files: 2, rows: 5, skippedRows: 1 });
    expect(report.testcases).toEqual({ passed: 10, failed: 2, skipped: 3 });
    expect(report.rowlessFailures).toEqual([]);
    expect(report.exitCode).toBe(1);
    expect(report.github.url).toBe("https://github.com/cybermonklabs/legion/actions/runs/77");

    const text = markdown(report);
    expect(text).toContain(`- Seed: \`${SEED}\``);
    expect(text).toContain(reproduce);
    expect(text).toContain(
      "[run 77, attempt 1](https://github.com/cybermonklabs/legion/actions/runs/77)"
    );
    expect(text).not.toContain("steady.test.ts");
    const errors = annotations(report).filter((line) => line.startsWith("::error "));
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStartWith(
      "::error file=packages/dispatch/flaky.test.ts,title=Flaky unit test::" +
        `outer > fails after its first run failed 2/3 runs (seed ${SEED}): `
    );
  },
  rowLimit("short")
);

test(
  "a row that fails on every run is named 3 of 3, with a command that runs the file once",
  async () => {
    // The lie: a row that fails every run is called flaky, and its command asks for reruns it
    // does not need.
    const report = summarise(
      await laneRun({
        "broken.test.ts": `import { test } from "bun:test";\n\ntest("always fails", () => {\n  throw new Error("always");\n});\n`,
      })
    );
    expect(report.failingRows).toEqual([
      {
        file: "broken.test.ts",
        name: "always fails",
        fails: 3,
        runs: 3,
        firstFailedRun: 1,
        message: "always",
        reproduce: `bun run test:harness broken.test.ts --seed=${SEED}`,
      },
    ]);
    expect(report.exitCode).toBe(1);
    expect(annotations(report)[0]).toStartWith(
      "::error file=packages/dispatch/broken.test.ts,title=Failing unit test::" +
        `always fails failed 3/3 runs (seed ${SEED}): always`
    );
  },
  rowLimit("short")
);

test(
  "a junit file with no testcase is refused as a failure that belongs to no row",
  async () => {
    // The lie: a run that tested nothing reads as a clean week. Bun 1.4.4 writes no junit file
    // when no testcase ran, so this one is a real file with its suites taken out.
    const run = await laneRun({ "steady.test.ts": passes });
    if (!("text" in run.junit)) throw new Error(`Bun wrote no junit file:\n${run.log}`);
    const [declaration, root] = run.junit.text.split("\n");
    expect(root).toStartWith("<testsuites ");
    const empty = { ...run, junit: { text: `${declaration}\n${root}\n</testsuites>\n` } };
    expect(run.exitCode).toBe(0);
    const report = summarise(empty);
    expect(kinds(report)).toEqual(["no-testcase"]);
    expect(report.failingRows).toEqual([]);
    expect(report.exitCode).toBe(1);
  },
  rowLimit("short")
);

test(
  "a missing junit file is refused as a failure that belongs to no row",
  async () => {
    // The lie: Bun runs no test, exits 0 and writes no junit file, and the report reads that as
    // no failure.
    const run = await laneRun({
      "empty.test.ts": `import { describe } from "bun:test";\n\ndescribe("holds no test", () => {});\n`,
    });
    expect(run.exitCode).toBe(0);
    expect("unreadable" in run.junit).toBe(true);
    const report = summarise(run);
    expect(kinds(report)).toEqual(["junit-unreadable"]);
    expect(report.exitCode).toBe(1);
  },
  rowLimit("short")
);

test(
  "a non-zero exit of Bun with no failing testcase is a failure that belongs to no row",
  async () => {
    // The lie: a file that fails to load leaves no testcase in the junit file. Every testcase
    // there passed, so the report would read as clean although Bun failed.
    const run = await laneRun({
      "steady.test.ts": passes,
      "throws-on-load.test.ts": `import { test } from "bun:test";\n\ntest("never runs", () => {});\nthrow new Error("the file fails to load");\n`,
    });
    expect(run.exitCode).not.toBe(0);
    const report = summarise(run);
    expect(report.failingRows).toEqual([]);
    expect(kinds(report)).toEqual(["bun-exit", "bun-errors"]);
    expect(report.bunLogTail.join("\n")).toContain("the file fails to load");
    expect(report.exitCode).toBe(1);
    const errors = annotations(report).filter((line) => line.startsWith("::error "));
    expect(errors).toHaveLength(2);
    expect(errors[0]).toStartWith(
      "::error title=Failure outside any test::Bun exited with status 1"
    );
  },
  rowLimit("short")
);

test(
  "a file whose rows did not all run every time is a failure that belongs to no row",
  async () => {
    // The lie: a row that runs on fewer reruns than asked reads as passing all of them.
    const run = await laneRun({
      "first-load-only.test.ts": `import { test } from "bun:test";\n\nconst counter = globalThis as { loads?: number };\ncounter.loads = (counter.loads ?? 0) + 1;\ntest("always here", () => {});\nif (counter.loads === 1) test("only on the first run", () => {});\n`,
    });
    expect(run.exitCode).toBe(0);
    const report = summarise(run);
    expect(kinds(report)).toEqual(["uneven-file"]);
    expect(report.exitCode).toBe(1);
  },
  rowLimit("short")
);

test(
  "a row whose name holds &, < and a double quote is reported by its real name",
  async () => {
    // The lie: the report names a row as the junit file escapes it, which no one can search for.
    const report = summarise(
      await laneRun(
        {
          "names.test.ts": `import { describe, test } from "bun:test";\n\ndescribe("a <describe>", () => {\n  test('keeps & < and " in its name', () => {\n    throw new Error('bad & <x> "y"');\n  });\n});\n`,
        },
        1
      )
    );
    expect(report.failingRows.map(({ name, message }) => ({ name, message }))).toEqual([
      { name: 'a <describe> > keeps & < and " in its name', message: 'bad & <x> "y"' },
    ]);
    expect(markdown(report)).toContain('`a <describe> > keeps & < and " in its name`');
  },
  rowLimit("short")
);

test(
  "a row that throws an error with no message is reported with the error and the line that threw it",
  async () => {
    // The lie: Bun writes no message for an error that has none, and writes its text and stack
    // only as the failure's body. A report that reads only the message names the row and says
    // nothing of what failed or where.
    const report = summarise(
      await laneRun(
        {
          "no-message.test.ts": `import { test } from "bun:test";\n\ntest("throws an error with no message", () => {\n  throw new Error("");\n});\n`,
        },
        1
      )
    );
    expect(report.failingRows).toEqual([
      {
        file: "no-message.test.ts",
        name: "throws an error with no message",
        fails: 1,
        runs: 1,
        firstFailedRun: 1,
        message: expect.stringMatching(/^Error\n\s+at no-message\.test\.ts:4:\d+$/),
        reproduce: `bun run test:harness no-message.test.ts --seed=${SEED}`,
      },
    ]);
    expect(report.rowlessFailures).toEqual([]);
  },
  rowLimit("short")
);

test(
  "the annotation of a row escapes the newline and the percent sign of its message",
  async () => {
    // The lie: GitHub cuts an annotation at its first raw newline, and reads a raw % as the start
    // of an escape, so the message it shows is not the failure's.
    const report = summarise(
      await laneRun(
        {
          "lines.test.ts": `import { test } from "bun:test";\n\ntest("fails on two lines", () => {\n  throw new Error("first line\\nsecond line, 100% sure");\n});\n`,
        },
        1
      )
    );
    const [error] = annotations(report);
    expect(error).toBe(
      "::error file=packages/dispatch/lines.test.ts,title=Failing unit test::" +
        `fails on two lines failed 1/1 runs (seed ${SEED}): first line%0Asecond line, 100%25 sure`
    );
    expect(annotations(report).every((line) => !line.includes("\n"))).toBe(true);
  },
  rowLimit("short")
);

test(
  "past GitHub's 10 errors a step, the failure outside any test comes first and the last error counts the rows left out",
  async () => {
    // The lie: GitHub keeps 10 error annotations a step and drops the rest with no word. A
    // failure outside any test printed after the rows is dropped with them, and the rows past the
    // tenth error vanish from the run's page.
    const run = await laneRun({ "steady.test.ts": passes }, 1);
    const report: Report = {
      ...summarise(run),
      failingRows: Array.from({ length: 12 }, (_, index) => ({
        file: "broken.test.ts",
        name: `row ${index + 1}`,
        fails: 1,
        runs: 1,
        firstFailedRun: 1,
        message: "broken",
        reproduce: `bun run test:harness broken.test.ts --seed=${SEED}`,
      })),
      rowlessFailures: [{ kind: "bun-errors", text: "Bun counted 1 error outside any test." }],
    };
    expect(annotations(report)).toEqual([
      `::error title=Failure outside any test::Bun counted 1 error outside any test. (seed ${SEED})`,
      ...[1, 2, 3, 4, 5, 6, 7, 8].map(
        (count) =>
          "::error file=packages/dispatch/broken.test.ts,title=Failing unit test::" +
          `row ${count} failed 1/1 runs (seed ${SEED}): broken`
      ),
      "::error title=More failures in report.md::" +
        `report.md lists 4 more failing rows: GitHub keeps 10 errors a step (seed ${SEED}).`,
      expect.stringMatching(/^::notice /),
    ]);
  },
  rowLimit("short")
);

test(
  "the report gives the machine's memory from its readings, and says when there were none",
  async () => {
    // The lie: a run that took no reading shows 0 MiB, which reads as a measurement. Or the
    // report takes the first or the last reading, not the lowest MemAvailable, and shows less
    // than the most memory in use.
    const run = await laneRun({ "steady.test.ts": passes }, 1);
    const gibibyte = 1024 * 1024; // in KiB, as /proc/meminfo counts
    const measured = summarise({
      ...run,
      memory: [
        { memTotalKiB: 16 * gibibyte, memAvailableKiB: 12 * gibibyte },
        { memTotalKiB: 16 * gibibyte, memAvailableKiB: 6 * gibibyte },
        { memTotalKiB: 16 * gibibyte, memAvailableKiB: 10 * gibibyte },
      ],
    });
    expect(measured.machineMemory).toEqual({
      memTotalMiB: 16384,
      lowestAvailableMiB: 6144,
      mostInUseMiB: 10240,
      samples: 3,
    });
    const reading =
      "MemTotal 16384 MiB, lowest MemAvailable 6144 MiB, so 10240 MiB in use at the most, " +
      "from 3 readings of /proc/meminfo, one at the start and then one every 5 s";
    expect(markdown(measured)).toContain(
      `- Machine memory, which counts every process on the machine and not Bun's alone: ${reading}`
    );
    expect(annotations(measured).at(-1)).toContain(reading);

    const unmeasured = summarise({ ...run, memory: [] });
    expect(unmeasured.machineMemory).toBeNull();
    for (const text of [markdown(unmeasured), annotations(unmeasured).at(-1) ?? ""]) {
      expect(text).toContain("not measured, because /proc/meminfo could not be read");
      expect(text).not.toMatch(/\b0 MiB/);
    }
  },
  rowLimit("short")
);

test(
  "every seed the tool accepts, Bun accepts, and the tool refuses the first one past them",
  async () => {
    // The lie: the tool draws a seed Bun refuses, so the weekly run stops before any test.
    const options = (seed: string) =>
      parseArguments(["--lane", "web", "--out", "out", "--seed", seed], () => 7);
    expect(options("0")).toEqual({
      options: { lane: "web", out: "out", reruns: 20, seed: 0, deadlineSeconds: null },
    });
    expect(options("4294967295")).toMatchObject({ options: { seed: 4294967295 } });
    for (const refused of ["4294967296", "-1", "1.5", "0x10", ""]) {
      expect(options(refused)).toHaveProperty("problem");
    }
    expect(parseArguments(["--lane", "web", "--out", "out"], () => 7)).toMatchObject({
      options: { seed: 7 },
    });

    const directory = scratch();
    await Bun.write(join(directory, "steady.test.ts"), passes);
    for (const seed of ["0", "4294967295"]) {
      expect((await spawnBun(directory, ["test", `--seed=${seed}`])).code).toBe(0);
    }
    expect((await spawnBun(directory, ["test", "--seed=4294967296"])).code).not.toBe(0);
  },
  // The three runs of Bun, one after another, each a bounded child under the short bound.
  rowLimit("short", "short", "short")
);

test(
  "an --out that names a file is refused as a bad command line, and the file is left as it was",
  async () => {
    // The lie: the tool throws on an --out that names a file and exits 1, the status of a run
    // whose rows failed, although no test ran. Or it writes over the file it was given.
    const directory = scratch();
    const file = join(directory, "a-file");
    const text = "this file is no directory\n";
    await Bun.write(file, text);
    const { code, output } = await spawnBun(directory, [
      tool,
      "--lane",
      "web",
      "--reruns",
      "1",
      "--seed",
      "1",
      "--out",
      file,
    ]);
    expect(code).toBe(2);
    expect(output).toContain(`unit-repeat: --out ${file} cannot be the output directory: EEXIST`);
    expect(output).toContain("usage: bun run test:repeat --lane <web|web-cold|harness>");
    expect(output).not.toContain("seed=1 lane=web");
    expect(await Bun.file(file).text()).toBe(text);
  },
  rowLimit("short")
);

test(
  "a --deadline is a whole number of seconds of at least 1, and with none the tool projects nothing",
  () => {
    // The lie: a deadline the tool misreads, a fraction or a zero, holds every file's runs to a
    // deadline the leg does not have, and stops a leg that would have passed.
    const deadline = (...more: string[]) =>
      parseArguments(["--lane", "harness", "--out", "out", ...more], () => 0);
    expect(deadline("--deadline", "7800")).toMatchObject({ options: { deadlineSeconds: 7800 } });
    expect(deadline("--deadline", "1")).toMatchObject({ options: { deadlineSeconds: 1 } });
    expect(deadline()).toMatchObject({ options: { deadlineSeconds: null } });
    // As `--deadline=<value>`, which parseArgs takes whole even where the value starts with `-`.
    for (const refused of ["0", "-1", "1.5", "7800s", ""]) {
      expect(deadline(`--deadline=${refused}`)).toHaveProperty("problem");
    }
  },
  rowLimit()
);

/** One line of a progress file, as e2e/tools/unit-repeat-progress.ts writes it. */
function progressLine(fields: Readonly<Record<string, string | number | boolean>>): string {
  return JSON.stringify(fields);
}

test(
  "a stop names each file a worker was in, with its run and the row it was in, and passes over a finished file",
  () => {
    // The lie: a leg stopped at its deadline reads as one nameless timeout, or names a file every
    // run of which had ended, or names the row in hand by the wrong place in the seed's order, or
    // takes a row whose `end` a throwing afterEach skipped for a row still running.
    const lines = [
      // Worker 1 ran a.test.ts's first run to its end, then began the second run's rows: row 2 of
      // run 2 is in hand.
      progressLine({ event: "load", load: "a", at: 1_000, file: "a.test.ts", pid: 1 }),
      progressLine({ event: "run", load: "a", at: 1_001 }),
      progressLine({ event: "start", load: "a", at: 1_002 }),
      progressLine({ event: "end", load: "a", at: 1_003 }),
      progressLine({ event: "done", load: "a", at: 1_004 }),
      progressLine({ event: "run", load: "a", at: 1_005 }),
      progressLine({ event: "start", load: "a", at: 1_006 }),
      progressLine({ event: "end", load: "a", at: 1_007 }),
      progressLine({ event: "start", load: "a", at: 4_000 }),
      // Worker 2 finished b.test.ts's two runs and loaded c.test.ts, whose first row ended: a
      // hook or the code between rows holds it.
      progressLine({ event: "load", load: "b", at: 1_000, file: "b.test.ts", pid: 2 }),
      progressLine({ event: "run", load: "b", at: 1_001 }),
      progressLine({ event: "done", load: "b", at: 1_002 }),
      progressLine({ event: "run", load: "b", at: 1_003 }),
      progressLine({ event: "done", load: "b", at: 1_004 }),
      progressLine({ event: "load", load: "c", at: 2_000, file: "c.test.ts", pid: 2 }),
      progressLine({ event: "run", load: "c", at: 2_001 }),
      progressLine({ event: "start", load: "c", at: 2_002 }),
      progressLine({ event: "end", load: "c", at: 7_000 }),
      // Worker 3 finished d.test.ts alone: no file of its is running.
      progressLine({ event: "load", load: "d", at: 1_000, file: "d.test.ts", pid: 3 }),
      progressLine({ event: "run", load: "d", at: 1_001 }),
      progressLine({ event: "done", load: "d", at: 1_002 }),
      progressLine({ event: "run", load: "d", at: 1_003 }),
      progressLine({ event: "done", load: "d", at: 1_004 }),
      // Worker 4 is in e.test.ts's own code: no run of it has begun.
      progressLine({ event: "load", load: "e", at: 9_000, file: "e.test.ts", pid: 4 }),
      // Worker 5 died in f.test.ts's first row before the stop, a crash of its own or a kill from
      // outside Bun: the stop names it as a file its worker died in, and not as running.
      progressLine({ event: "load", load: "f", at: 1_000, file: "f.test.ts", pid: 5 }),
      progressLine({ event: "run", load: "f", at: 1_001 }),
      progressLine({ event: "start", load: "f", at: 1_002 }),
      // The last line of a file read while a worker wrote it can be cut short.
      '{"event":"sta',
      // Worker 6: g.test.ts's first row's afterEach threw, which skips the preload's `end`, then
      // its second row began and ended, and a hook after it holds the worker. The second start
      // shows that the first row ended.
      progressLine({ event: "load", load: "g", at: 5_000, file: "g.test.ts", pid: 6 }),
      progressLine({ event: "run", load: "g", at: 5_001 }),
      progressLine({ event: "start", load: "g", at: 5_002 }),
      progressLine({ event: "start", load: "g", at: 5_003 }),
      progressLine({ event: "end", load: "g", at: 5_500 }),
      // Worker 7: h.test.ts runs its rows at once; of two begun, one ended.
      progressLine({
        event: "load",
        load: "h",
        at: 8_000,
        file: "h.test.ts",
        pid: 7,
        atOnce: true,
      }),
      progressLine({ event: "run", load: "h", at: 8_001 }),
      progressLine({ event: "start", load: "h", at: 8_002 }),
      progressLine({ event: "start", load: "h", at: 8_003 }),
      progressLine({ event: "end", load: "h", at: 8_004 }),
    ];
    const stop: Stop = {
      cause: { by: "signal", signal: "SIGTERM" },
      at: 10_000,
      afterMs: 9_500,
      afterBun: false,
      progress: { text: lines.join("\n") },
      alive: [1, 2, 3, 4, 6, 7],
      names: {
        "a.test.ts": { names: ["a one", "outer > a two", "a three"] },
        "c.test.ts": { unreadable: "the run that reads its rows' names exited 1" },
        "g.test.ts": { names: ["g one", "g two"] },
        "f.test.ts": { names: ["f one", "f two"] },
      },
      bunEnd: null,
      namesRuns: {},
    };
    const lane = { reruns: 2, seed: SEED, script: "test:harness" };
    expect(runningFiles(stop, lane)).toEqual([
      {
        file: "a.test.ts",
        run: 2,
        place: "row",
        rowsBegun: 2,
        rowsRunning: 0,
        rowName: "outer > a two",
        nameUnread: null,
        quietSeconds: 6,
        reproduce: `bun run test:harness a.test.ts --seed=${SEED} --rerun-each=2`,
      },
      {
        file: "g.test.ts",
        run: 1,
        place: "after-row",
        rowsBegun: 2,
        rowsRunning: 0,
        rowName: "g two",
        nameUnread: null,
        quietSeconds: 4.5,
        reproduce: `bun run test:harness g.test.ts --seed=${SEED}`,
      },
      {
        file: "c.test.ts",
        run: 1,
        place: "after-row",
        rowsBegun: 1,
        rowsRunning: 0,
        rowName: null,
        nameUnread: "the run that reads its rows' names exited 1",
        quietSeconds: 3,
        reproduce: `bun run test:harness c.test.ts --seed=${SEED}`,
      },
      {
        file: "h.test.ts",
        run: 1,
        place: "rows-at-once",
        rowsBegun: 2,
        rowsRunning: 1,
        rowName: null,
        nameUnread: null,
        quietSeconds: 2,
        reproduce: `bun run test:harness h.test.ts --seed=${SEED}`,
      },
      {
        file: "e.test.ts",
        run: 1,
        place: "loading",
        rowsBegun: 0,
        rowsRunning: 0,
        rowName: null,
        nameUnread: null,
        quietSeconds: 1,
        reproduce: `bun run test:harness e.test.ts --seed=${SEED}`,
      },
    ]);
    expect(diedFiles({ stop, early: null }, lane)).toEqual([
      {
        file: "f.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowsRunning: 0,
        rowName: "f one",
        nameUnread: null,
        quietSeconds: 9,
        reproduce: `bun run test:harness f.test.ts --seed=${SEED}`,
      },
    ]);

    // The report of that stop: Bun wrote no junit file and exited 143, which the stop explains,
    // so the one failure outside any test is the stop, and each running file has an error of its
    // own, the row's name in it.
    const report = summarise({
      lane: "harness",
      target: "e2e/__tests__",
      seed: SEED,
      reruns: 2,
      wallMs: 9_600,
      exitCode: 143,
      signal: null,
      junit: { unreadable: "Bun wrote no junit file: junit.xml is missing." },
      log: "",
      environment: {},
      memory: [],
      stop,
      early: null,
    });
    expect(kinds(report)).toEqual(["stopped", "worker-died"]);
    expect(report.exitCode).toBe(1);
    const errors = annotations(report).filter((line) => line.startsWith("::error "));
    expect(errors).toEqual([
      expect.stringContaining("The leg was stopped by SIGTERM after 9.5 s, before Bun ended"),
      expect.stringContaining("1 test file was cut short before the stop"),
      "::error file=packages/dispatch/a.test.ts,title=Running when the leg was stopped::a.test.ts: " +
        'in row 2, "outer > a two", or a hook after it, of run 2 of 2, 6.0 s since it began, when ' +
        `SIGTERM stopped the leg after 9.5 s (seed ${SEED}). Run it again from packages/dispatch: ` +
        `bun run test:harness a.test.ts --seed=${SEED} --rerun-each=2`,
      expect.stringContaining('g.test.ts: in run 1 of 2, after row 2, "g two", ended'),
      expect.stringContaining(
        "c.test.ts: in run 1 of 2, after row 1, whose name was not read (the run that reads its " +
          "rows' names exited 1), ended"
      ),
      expect.stringContaining(
        "h.test.ts: in run 1 of 2, in 1 row of the 2 begun, which the file runs at once"
      ),
      expect.stringContaining("e.test.ts: in run 1 of 2, before it began"),
      "::error file=packages/dispatch/f.test.ts,title=Running when its worker died::f.test.ts: in " +
        'row 1, "f one", or a hook after it, of run 1 of 2, 9.0 s since it began, when its worker ' +
        `or Bun's test process died (seed ${SEED}). Run it again from packages/dispatch: ` +
        `bun run test:harness f.test.ts --seed=${SEED}`,
    ]);
    expect(markdown(report)).toContain("### The leg was stopped while 5 test files were running");
    expect(markdown(report)).toContain(
      "### 1 test file was cut short when a worker or Bun's test process died"
    );

    // Bun's junit file after a stop: a `(worker crashed)` testcase says Bun had not taken in that
    // file's results when the stop came. It is named as such, and no failing row is made of it,
    // unless its worker died before the stop: then the file is the one it died in.
    const crashed = (file: string) =>
      `  <testsuite name="${file}" file="${file}" tests="1" assertions="0" failures="1" skipped="0" time="1" hostname="runner">\n` +
      `    <testcase name="(worker crashed)" classname="" time="0" file="${file}" assertions="0">\n` +
      `      <failure type="Error" message="worker process crashed before reporting results" />\n` +
      "    </testcase>\n  </testsuite>\n";
    const withJunit = summarise({
      lane: "harness",
      target: "e2e/__tests__",
      seed: SEED,
      reruns: 2,
      wallMs: 9_600,
      exitCode: 143,
      signal: null,
      junit: {
        text:
          '<?xml version="1.0" encoding="UTF-8"?>\n' +
          '<testsuites name="bun test" tests="2" assertions="0" failures="2" skipped="0" time="1">\n' +
          `${crashed("a.test.ts")}${crashed("f.test.ts")}</testsuites>\n`,
      },
      log: "",
      environment: {},
      memory: [],
      stop,
      early: null,
    });
    expect(withJunit.failingRows).toEqual([]);
    expect(withJunit.stop?.unreported).toEqual(["a.test.ts"]);
    expect(withJunit.died.map((file) => file.file)).toEqual(["f.test.ts"]);
    expect(kinds(withJunit)).toEqual(["stopped", "worker-died"]);
    expect(withJunit.rowlessFailures[0].text).toEndWith(
      " Bun had not reported the results of 1 file when the stop came: a.test.ts."
    );

    // A bound that ends a run is named: Bun's grace after the stop, and the bound of a run that
    // reads a file's names. One that does not is given with its time.
    const bounded = summarise({
      lane: "harness",
      target: "e2e/__tests__",
      seed: SEED,
      reruns: 2,
      wallMs: 9_600,
      exitCode: null,
      signal: "SIGKILL",
      junit: { unreadable: "Bun wrote no junit file: junit.xml is missing." },
      log: "",
      environment: {},
      memory: [],
      stop: {
        ...stop,
        bunEnd: { ms: 3_004, boundMs: 3_000, killed: true },
        namesRuns: {
          "a.test.ts": { ms: 812, boundMs: 2_000, killed: false, read: false },
          "g.test.ts": { ms: 2_003, boundMs: 2_000, killed: true, read: false },
        },
      },
      early: null,
    });
    expect(bounded.rowlessFailures[0].text).toEndWith(
      " Bun did not end within its 3 s grace after the stop, so the tool killed its process " +
        "group, and its junit file can lack rows that ended."
    );
    const text = markdown(bounded);
    expect(text).toContain("- Bun, after the stop, was killed at its 3.0 s bound");
    expect(text).toContain(
      "- The run that read the names of `a.test.ts`'s rows ended after 0.8 s of its 2.0 s bound"
    );
    expect(text).toContain(
      "- The run that read the names of `g.test.ts`'s rows was killed at its 2.0 s bound"
    );
  },
  rowLimit()
);

/** What the tool's projection, with `reruns` and a deadline of `deadlineSeconds` from `start`,
 *  names of a progress file holding `text`: the file read through `progressTail`, as the tool reads
 *  it, and each line taken by the reader a stop uses. */
function projectedFrom(
  text: string,
  start: number,
  reruns: number,
  deadlineSeconds: number
): Overrun[] {
  const path = join(scratch(), "progress.jsonl");
  writeFileSync(path, text);
  const reader = unitRepeat.progressTail(path);
  try {
    return unitRepeat.projection(start, reruns, deadlineSeconds)(reader.read());
  } finally {
    reader.close();
  }
}

test(
  "a file whose ended runs project its runs past the deadline is named, and a file that can still end in time is not",
  () => {
    // The lie: a leg runs to its deadline for a file whose first run already showed its runs
    // cannot end by it, or the projection stops a leg that could still pass: it takes a run's
    // mean, where a slow first run and fast later ones end in time; it reads a projection that
    // lands on the deadline as past it; it times a run from an earlier run's start; it times a
    // `done` that follows no `run`, so a slow file reads as fast; or it names a file with no run
    // ended, or every run ended. The leg starts at 1,000 s on the progress file's clock, with a
    // deadline of 7,800 s and 20 reruns; every time below is in seconds from that start.
    const start = 1_000_000;
    const at = (seconds: number) => start + seconds * 1000;
    const lines: string[] = [];
    // A load of `<load>.test.ts` at `loadedAt`, and each of its runs as [began, ended], one row a
    // run; a run whose end is null began and has not ended, as is one whose `done` an earlier
    // preload's throwing afterAll skipped.
    const file = (
      load: string,
      loadedAt: number,
      runs: readonly (readonly [number, number | null])[]
    ) => {
      lines.push(
        progressLine({
          event: "load",
          load,
          at: at(loadedAt),
          file: `${load}.test.ts`,
          pid: 1,
          atOnce: false,
        })
      );
      for (const [began, ended] of runs) {
        lines.push(progressLine({ event: "run", load, at: at(began) }));
        lines.push(progressLine({ event: "start", load, at: at(began) }));
        if (ended === null) continue;
        lines.push(progressLine({ event: "end", load, at: at(ended) }));
        lines.push(progressLine({ event: "done", load, at: at(ended) }));
      }
    };
    // One run of 450.5 s ended at 551 s: 19 more end at 9,110.5 s at the soonest.
    file("slow", 100, [[100.5, 551]]);
    // One run of 500 s ended at 700 s: 19 more end at 10,200 s, the latest, so named first.
    file("slower", 200, [[200, 700]]);
    // Three runs of 60 s: 17 more end at 1,200 s.
    file("fits", 0, [
      [0, 60],
      [60, 120],
      [120, 180],
    ]);
    // A first run of 500 s and a second of 300 s: as fast as the fastest, 18 more end at 6,200 s;
    // as their mean of 400 s they would end at 8,000 s, past the deadline.
    file("faster-later", 0, [
      [0, 500],
      [500, 800],
    ]);
    // One run of 390 s: 19 more end at 7,800 s, on the deadline and not past it.
    file("on-the-deadline", 0, [[0, 390]]);
    // A run begun and not ended: nothing to project from. Taken as ended it would carry no
    // duration, and project to never.
    file("unended", 0, [[0, null]]);
    // Every run ended, the last at 8,000 s, past the deadline: nothing left to come, so nothing to
    // project, however late it ended.
    file(
      "finished",
      0,
      Array.from({ length: 20 }, (_, run) => [run * 400, (run + 1) * 400] as const)
    );
    // Two runs of 300 s, the first of whose `done` an earlier preload's throwing afterAll skipped:
    // both count as ended, the second timed from its own start, so 18 more end at 6,000 s. Timed
    // from the first run's start, it would read 600 s, and 18 more would end at 11,400 s.
    file("skipped-done", 0, [
      [0, null],
      [300, 600],
    ]);
    // A `done` at 1 s that follows no `run`, as when an earlier preload's throwing beforeAll skips
    // the tool's, and then one run of 450 s that ended at 452 s: 19 more end at 9,002 s. Counting
    // and timing the first `done` from the load would give 2 runs ended and a fastest of 1 s,
    // so 18 more would end at 470 s, inside the deadline.
    lines.push(
      progressLine({
        event: "load",
        load: "done-before-run",
        at: at(0),
        file: "done-before-run.test.ts",
        pid: 1,
        atOnce: false,
      }),
      progressLine({ event: "done", load: "done-before-run", at: at(1) }),
      progressLine({ event: "run", load: "done-before-run", at: at(2) }),
      progressLine({ event: "start", load: "done-before-run", at: at(2) }),
      progressLine({ event: "end", load: "done-before-run", at: at(452) }),
      progressLine({ event: "done", load: "done-before-run", at: at(452) })
    );
    // One run of 390.001 s: 19 more end at 7,800.02 s, just past the deadline, which the report
    // rounds up, never to the deadline itself.
    lines.push(
      progressLine({
        event: "load",
        load: "just-past",
        at: start,
        file: "just-past.test.ts",
        pid: 1,
        atOnce: false,
      }),
      progressLine({ event: "run", load: "just-past", at: start }),
      progressLine({ event: "done", load: "just-past", at: start + 390_001 })
    );
    // The last line, cut short as a worker's write can be when the file is read.
    const text = `${lines.join("\n")}\n{"event":"done","load":"fits","at":`;
    expect(projectedFrom(text, start, 20, 7800)).toEqual([
      { file: "slower.test.ts", runsEnded: 1, fastestSeconds: 500, projectedSeconds: 10200 },
      { file: "slow.test.ts", runsEnded: 1, fastestSeconds: 450.5, projectedSeconds: 9110.5 },
      {
        file: "done-before-run.test.ts",
        runsEnded: 1,
        fastestSeconds: 450,
        projectedSeconds: 9002,
      },
      { file: "just-past.test.ts", runsEnded: 1, fastestSeconds: 390, projectedSeconds: 7800.1 },
    ]);
    // Each of them inside a deadline past its projection: none is named.
    expect(projectedFrom(text, start, 20, 10_201)).toEqual([]);
    // With an empty progress file, nothing is named.
    expect(projectedFrom("", start, 20, 7800)).toEqual([]);
  },
  rowLimit()
);

test(
  "a file whose done an earlier preload skipped is at the same run in the stop's report and in the projection",
  () => {
    // The lie: a `done` that an earlier preload's throwing afterAll skipped is counted otherwise by
    // the stop's report than by the projection, or neither counts the run it would have ended: one
    // report then says the file had 1 of 3 runs ended while its running section says it was in run
    // 2, or a file whose runs all ended in time is stopped. Here worker 7's file ran twice, its
    // first `done` skipped and its second written, and the leg stopped after it.
    const start = 1_000_000;
    const at = (seconds: number) => start + seconds * 1000;
    const lines = [
      progressLine({
        event: "load",
        load: "a",
        at: at(0),
        file: "a.test.ts",
        pid: 7,
        atOnce: false,
      }),
      progressLine({ event: "run", load: "a", at: at(0) }),
      progressLine({ event: "start", load: "a", at: at(0) }),
      progressLine({ event: "end", load: "a", at: at(300) }),
      progressLine({ event: "run", load: "a", at: at(300) }),
      progressLine({ event: "start", load: "a", at: at(300) }),
      progressLine({ event: "end", load: "a", at: at(600) }),
      progressLine({ event: "done", load: "a", at: at(600) }),
    ];
    const text = `${lines.join("\n")}\n`;
    const stop: Stop = {
      cause: { by: "signal", signal: "SIGTERM" },
      at: at(700),
      afterMs: 700_000,
      afterBun: false,
      progress: { text },
      alive: [7],
      names: { "a.test.ts": { names: ["a one"] } },
      bunEnd: null,
      namesRuns: {},
    };
    const [running] = runningFiles(stop, { reruns: 3, seed: SEED, script: "test:harness" });
    const [overrun] = projectedFrom(text, start, 3, 1);
    // Both runs ended: the stop names the file before its third run, and the projection counts
    // two runs ended and times the second.
    expect(running).toMatchObject({ file: "a.test.ts", run: 3, place: "loading" });
    expect(overrun).toEqual({
      file: "a.test.ts",
      runsEnded: 2,
      fastestSeconds: 300,
      projectedSeconds: 900,
    });
    // With two reruns the file has ended every run, by 600 s, inside a 750 s deadline: nothing to
    // project, and nothing named.
    expect(projectedFrom(text, start, 2, 750)).toEqual([]);
  },
  rowLimit()
);

test(
  "the tool's reader of the progress file takes each line once, whole, however the writes split it",
  async () => {
    // The lie: the reader that feeds the projection drops a line cut at a read, takes it twice,
    // or loses the lines past its buffer, so a file's runs are miscounted and the leg is stopped
    // falsely, or never. Here the reader reads a file that is not there yet, then a line in two
    // writes with a read between them, then more than its 64 KiB buffer at once.
    const directory = scratch();
    const path = join(directory, "progress.jsonl");
    const reader = unitRepeat.progressTail(path);
    try {
      expect(reader.read()).toEqual([]);
      const line = (load: string, at: number) => `${progressLine({ event: "run", load, at })}\n`;
      const first = line("first", 1);
      writeFileSync(path, first.slice(0, 10));
      expect(reader.read()).toEqual([]);
      appendFileSync(path, first.slice(10));
      expect(reader.read()).toEqual([{ event: "run", load: "first", at: 1 }]);
      expect(reader.read()).toEqual([]);
      const many = Array.from({ length: 3000 }, (_, index) => line(`load-${index}`, index)).join(
        ""
      );
      expect(many.length).toBeGreaterThan(2 ** 16);
      appendFileSync(path, many);
      const read = reader.read();
      expect(read).toHaveLength(3000);
      expect(read[0]).toEqual({ event: "run", load: "load-0", at: 0 });
      expect(read[2999]).toEqual({ event: "run", load: "load-2999", at: 2999 });
      expect(new Set(read.map((each) => each.load)).size).toBe(3000);
    } finally {
      reader.close();
    }
  },
  rowLimit()
);

/** The python3 `asSubreaper` runs, resolved once, here, under the caller's own HOME: never a mise
 *  shim, which under the rows' HOME of their own refuses the caller's mise config, or finds no
 *  version, and exits 1 before the driver runs (`hostTool`). */
const python3 = hostTool("python3");

/** Runs the rest of its arguments as a child subreaper: `prctl(PR_SET_CHILD_SUBREAPER)`, which is
 *  option 36, and then an exec of them, which keeps it. So each process the command's tree leaves
 *  when its parent ends re-parents to the command, whatever process group or session it went to,
 *  and the command can list its whole tree from its own `/proc/<pid>/task/<tid>/children`, with no
 *  read of any other process on the machine. Where `prctl` refuses, it exits 1 saying so, and the
 *  command never runs. A host with no python3 but a mise shim fails the row here, by name. */
function asSubreaper(): string[] {
  if (python3 === null) throw new Error("this host has no python3 on PATH that is no mise shim");
  return [
    python3,
    "-c",
    "import ctypes, os, sys\n" +
      "if ctypes.CDLL(None, use_errno=True).prctl(36, 1, 0, 0, 0) != 0:\n" +
      "    sys.exit(f'prctl(PR_SET_CHILD_SUBREAPER) failed: errno {ctypes.get_errno()}')\n" +
      "os.execvp(sys.argv[1], sys.argv[1:])",
  ];
}

/** Bash for a driver that runs under `asSubreaper`. Once what it started has ended, `count` lists
 *  every process still below the driver, which is every process its tree left, and prints each one
 *  that nothing has killed or is ending as `left: <pid> <command line>`, then `left behind: <n>`.
 *  A process counts as killed once SIGKILL stands in its shared pending set (`ShdPnd`, where a kill
 *  of a process or a group puts it, and where it stays until the process is gone), and as ended
 *  once its stat, read after its status, says Z or X or carries PF_EXITING in its flags, or once
 *  its stat does not read and its pid's directory is gone. So a process that ends while the walk
 *  reads it is ended, whatever its status read gave: no file, an empty text (a read after the
 *  process is gone fails with ESRCH), or a text cut short. A file that does not read while its
 *  pid's directory is there, as one the reader may not read, says nothing of whether it ended.
 *  The walk reads with builtins only, so it starts no process that it would count itself, and it
 *  reads no process outside the driver's own tree.
 *
 *  `count` kills each process it finds that has not ended as soon as it has read it, so no process
 *  it has seen can start another, and the children of a process that ends go to the driver: each
 *  walk reads the driver's list again at its end, until that read finds no process the walk has
 *  not listed, or until it has read that list 12 times; a walk cut at that bound has not seen every
 *  process, and `count` never ends on one. A process that SIGKILL stands for can still adopt
 *  orphans until it begins to exit (the kernel skips only a reaper that is exiting). So `count`
 *  ends only on a whole walk that finds no process the walks before it had not seen, and that
 *  began once each process it saw alive had begun to exit or was gone; until then it walks again,
 *  after a wait of 10 ms where nothing new turned up. Each process it saw alive has 100 such waits
 *  from the moment it was seen, so 1 s or more after its SIGKILL, to begin to exit. That is its one
 *  wait, and only a tree that holds such a process waits. Such a walk has seen every process below
 *  the driver.
 *
 *  `shdpnd` reads a status whole, with one buffered `mapfile`, which never seeks back. A `read` per
 *  line seeks back after each line, and the kernel writes a status anew at each seek, so where a
 *  line above `ShdPnd:` changed width between two reads, the read after it begins inside its line,
 *  and `ShdPnd:` reads as `hdPnd:`. Several lines above it change width in a normal run: `State`,
 *  from `S (sleeping)` to `R (running)` each time a process wakes; `PPid`, when a process moves to
 *  the subreaper; `FDSize` and `Threads`, as a process opens files and starts threads, as Bun does;
 *  and `SigQ`, the count of signals queued for every process of the user, which on a busy runner
 *  can go from 10 to 9 between two reads. A process reads its own `State` as R, and `SigQ` moving
 *  is the explanation that reproduces a harness lane run where the driver read `no ShdPnd: line`
 *  in its own status on a kernel whose status has that line; no record shows the runner's `SigQ`
 *  at that moment. `mapfile` returns 0 where a read fails part way, with the lines it read: a
 *  status that reads no line counts as one that could not be read, and one cut short reads as a
 *  status with no `ShdPnd:` line, which is unknown; both fail closed.
 *  A children list is read with `read`, which assigns nothing where its file does not open, where
 *  its `2>` does not open, or where its read fails, before or after a part of the list: `c` then
 *  keeps `unread`, a word no list holds, and the list counts as one that could not be read.
 *
 *  It fails closed, printing `left behind: unknown: <why>`, wherever it could not tell: `capable`,
 *  before the driver starts anything, where the driver's own status has no `ShdPnd:` line, as
 *  under gVisor, or cannot be read, or its own children list is missing; `seen`, where that list
 *  does not show the pid the driver started, as `$1`; and `count`, where a process that has not
 *  ended has a status with no `ShdPnd:` line, which is unknown and not gone, where a status, a
 *  stat or a children list cannot be read while its process's directory is there, where the tree
 *  still changed after 10 walks, where the walk it would end on was cut at its bound, or where a
 *  process it saw alive had not begun to exit after its 100 waits. `PROC_ROOT` (default `/proc`)
 *  and `WALK_ROOT` (default the driver's own pid) are for the row that reads a stub process tree.
 *  Each redirection of a read goes after its `2>`, since bash applies them in order and reports a
 *  file it cannot open before a later `2>` applies.
 *
 *  It needs bash 4.4 or later (`mapfile -d ''`, `exec {fd}<>`, a `read -t` of a fraction of a
 *  second), and its first line refuses an older one by name; macOS's `/bin/bash` is 3.2. */
const leftBehind = `
((BASH_VERSINFO[0] * 100 + BASH_VERSINFO[1] >= 404)) || { echo "left behind: unknown: the walk needs bash 4.4 or later, and this is bash $BASH_VERSION"; exit 2; }
proc=\${PROC_ROOT:-/proc}
root=\${WALK_ROOT:-$$}
scratch=$(mktemp -d) && mkfifo "$scratch/never" || { echo "left behind: unknown: no scratch directory"; exit 2; }
trap 'rm -rf "$scratch"' EXIT
shdpnd() {
  local line status=()
  shd=""
  mapfile -t status 2>/dev/null <"$proc/$1/status" && ((\${#status[@]})) || return 1
  for line in "\${status[@]}"; do
    case $line in ShdPnd:*) shd=\${line#ShdPnd:}; shd=\${shd//[[:space:]]/}; return 0 ;; esac
  done
}
ended() {
  local stat fields
  if ! read -r stat 2>/dev/null <"$proc/$1/stat"; then
    [ -e "$proc/$1" ] && return 2
    return 0
  fi
  fields=(\${stat##*) })
  case \${fields[0]} in Z | X) return 0 ;; esac
  ((fields[6] & 4)) && return 0
  return 1
}
capable() {
  local shd children=no t
  shdpnd "$root" || { echo "left behind: unknown: could not read $proc/$root/status"; return 1; }
  for t in "$proc/$root"/task/*/children; do [ -r "$t" ] && children=yes; done
  [ -n "$shd" ] || { echo "left behind: unknown: no ShdPnd: line in $proc/$root/status"; return 1; }
  [ "$children" = yes ] || { echo "left behind: unknown: no children list under $proc/$root/task"; return 1; }
}
seen() {
  local t c
  for t in "$proc/$root"/task/*/children; do
    c=""; read -r c 2>/dev/null <"$t"
    case " $c " in *" $1 "*) return 0 ;; esac
  done
  return 1
}
children() {
  local d c
  kids=""
  for d in "$proc/$1"/task/*; do
    if [ "$d" = "$proc/$1/task/*" ]; then
      [ -e "$proc/$1" ] && hidden+=("$proc/$1/task")
      return
    fi
    c=unread
    read -r c 2>/dev/null <"$d/children"
    if [ "$c" = unread ]; then
      [ -e "$d" ] && hidden+=("$d/children")
      continue
    fi
    kids+=" $c"
  done
}
take() {
  local k
  for k in $kids; do
    case $listed in *" $k "*) ;; *) listed+="$k "; tree+=("$k"); queue+=("$k") ;; esac
  done
}
walk() {
  local queue=("$root") p kids listed=" " again=0
  tree=() hidden=() cut=no
  while :; do
    while ((\${#queue[@]})); do
      p=\${queue[0]}; queue=("\${queue[@]:1}")
      children "$p"
      take
    done
    children "$root"
    take
    ((\${#queue[@]})) || break
    ((++again <= 10)) || { cut=yes; break; }
  done
}
judge() {
  local shd
  if ! shdpnd "$1"; then
    ended "$1"
    case $? in 0) verdict=ended ;; *) verdict=unread; unreadable+=("$proc/$1/status") ;; esac
    return
  fi
  if [ -n "$shd" ] && ((0x$shd & 0x100)); then verdict=killed; return; fi
  ended "$1"
  case $? in
    0) verdict=ended ;;
    2) verdict=unread; unreadable+=("$proc/$1/stat") ;;
    *) if [ -n "$shd" ]; then verdict=left; else verdict=unknown; fi ;;
  esac
}
count() {
  local p t line verdict walks=0 waits=0 never counted=" " fresh argv lines=() alive=() dying=()
  local unknown=() unread=() unreadable=() late=() since=() changing=no short=no cut
  left=()
  exec {never}<>"$scratch/never"
  while :; do
    # Which processes seen alive can still adopt, read before the walk, so that the walk that
    # ends the count begins once none can.
    dying=()
    for p in "\${alive[@]}"; do
      kill -0 "$p" 2>/dev/null || continue
      ended "$p"
      (($? == 1)) && dying+=("$p")
    done
    walk
    for t in "\${hidden[@]}"; do case " \${unreadable[*]} " in *" $t "*) ;; *) unreadable+=("$t") ;; esac; done
    fresh=()
    for p in "\${tree[@]}"; do case $counted in *" $p "*) ;; *) fresh+=("$p"); counted+="$p " ;; esac; done
    if ((\${#fresh[@]} == 0)); then
      # The walk this count would end on stopped at its bound with processes still to read.
      [ "$cut" = yes ] && { short=yes; break; }
      ((\${#dying[@]})) || break
      for p in "\${dying[@]}"; do ((waits - since[$p] >= 100)) && late+=("$p"); done
      ((\${#late[@]})) && break
      ((++waits))
      read -t 0.01 -u "$never"
      continue
    fi
    ((++walks > 10)) && { changing=yes; break; }
    for p in "\${fresh[@]}"; do
      judge "$p"
      [ "$verdict" = ended ] && continue
      alive+=("$p"); since[$p]=$waits
      [ "$verdict" = killed ] && continue
      argv=(); line=""
      mapfile -d '' -t argv 2>/dev/null <"$proc/$p/cmdline"
      ((\${#argv[@]})) && printf -v line '%s ' "\${argv[@]}"
      lines+=("left: $p $line")
      kill -KILL "$p" 2>/dev/null
      case $verdict in left) left+=("$p") ;; unknown) unknown+=("$p") ;; unread) unread+=("$p") ;; esac
    done
  done
  exec {never}<&-
  for line in "\${lines[@]}"; do echo "$line"; done
  ((\${#unknown[@]})) && echo "left behind: unknown: no ShdPnd: line in the status of \${unknown[*]}"
  ((\${#unreadable[@]})) && echo "left behind: unknown: could not read \${unreadable[*]}"
  [ "$changing" = no ] || echo "left behind: unknown: the tree under $root still changed after 10 walks"
  [ "$short" = no ] || echo "left behind: unknown: the last walk under $root read the children of $root 12 times and still found processes it had not read"
  ((\${#late[@]})) && echo "left behind: unknown: \${late[*]} had not begun to exit 1 s after SIGKILL"
  ((\${#unknown[@]} + \${#unreadable[@]} + \${#late[@]})) || [ "$changing" = yes ] || [ "$short" = yes ] || echo "left behind: \${#left[@]}"
}
`;

/** What a leg the tool was stopped on left behind. */
interface StoppedLeg {
  readonly code: number;
  readonly stdout: string;
  readonly report: Report;
  /** Each process the leg left running once the tool had ended, nothing having killed it, as
   *  `<pid> <command line>`. */
  readonly left: readonly string[];
}

/** The processes a driver that ran `leftBehind` printed as left, or a throw, with the driver's
 *  output and its stderr, where it printed no count, `unknown`, or a count that disagrees with its
 *  list. `asSubreaper` prints a refused `prctl` on stderr, before the driver prints anything. */
function leftOf(stdout: string, stderr: string): string[] {
  const count = /^left behind: (\d+)$/m.exec(stdout);
  const left = [...stdout.matchAll(/^left: (.*)$/gm)].map((line) => line[1]);
  if (count === null || Number(count[1]) !== left.length) {
    throw new Error(
      `the driver could not list what the leg left behind:\n${stdout}\nits stderr:\n${stderr}`
    );
  }
  return left;
}

/** Whether this machine's `/proc/<pid>/status` has the `ShdPnd:` line `leftBehind` reads a kill
 *  from. gVisor's has none. Where it has none, each row that runs a driver is skipped by name,
 *  outside CI, and runs under `GITHUB_ACTIONS`, where its driver refuses by name
 *  (`left behind: unknown: no ShdPnd: line …`) and the row fails with that line. */
const shdPnd = (() => {
  try {
    return /^ShdPnd:/m.test(readFileSync("/proc/self/status", "utf8"));
  } catch {
    return false;
  }
})();

/** What keeps the first bash on `PATH`, the one each row here that runs `leftBehind` starts, from
 *  running it: a version older than the 4.4 `leftBehind` needs, or no bash at all; null where none.
 *  Where there is one, each such row is skipped outside CI, and this file says why once; under
 *  `GITHUB_ACTIONS` they run, and the driver's first line refuses by name (`left behind: unknown:
 *  the walk needs bash 4.4 or later, …`). */
const oldBash = (() => {
  let version = "";
  try {
    version = Bun.spawnSync(["bash", "-c", 'printf %s "$BASH_VERSION"']).stdout.toString();
  } catch {
    version = "";
  }
  const [major = 0, minor = 0] = version.split(".").map(Number);
  if (major > 4 || (major === 4 && minor >= 4)) return null;
  const found = version === "" ? "no bash runs" : `the first bash on PATH is ${version}`;
  if (process.env.GITHUB_ACTIONS !== "true") {
    console.error(
      `packages/dispatch/e2e/__tests__/unit-repeat.test.ts: the rows that run the walk (leftBehind) are skipped, since it needs bash 4.4 or later and ${found}.`
    );
  }
  return found;
})();

/** A row that runs `leftBehind` over a stub process tree: run wherever bash is 4.4 or later, and
 *  under `GITHUB_ACTIONS` in any case (`oldBash`). */
const bashRow = test.skipIf(oldBash !== null && process.env.GITHUB_ACTIONS !== "true");

/** A row that runs a driver over `leftBehind`: run wherever `ShdPnd` can be read and bash is 4.4
 *  or later, and under `GITHUB_ACTIONS` in any case (`shdPnd`, `oldBash`). */
const driverRow = test.skipIf(
  (!shdPnd || oldBash !== null) && process.env.GITHUB_ACTIONS !== "true"
);

/** Copies the tool and its preload into `directory` as a package of `files` under
 *  `e2e/__tests__`, with a `test:harness` of two workers whatever the machine's CPUs. Runs the
 *  tool there as the harness lane with `how.deadline?.reruns ?? 2` reruns, and sends the tool alone
 *  the SIGTERM the step's `timeout` sends, once every one of `marks` exists, or once the tool has
 *  ended first.
 *  The driver runs as its tree's subreaper (`asSubreaper`), and once the tool has ended it lists
 *  what the leg left (`leftBehind`): no read of the machine's other processes, and no wait for
 *  one to die. `bounds` are the tool's two stop bounds, which the caller sets so that its verdict
 *  rests on its marks and not on how long Bun or a names run takes. `how.hold`, where given, is a
 *  preload of the tool's own process, and a file the driver writes once it has sent the SIGTERM,
 *  which that preload can wait for. `how.killFrom`, where given, is a file that holds a pid: the
 *  driver sends that process a SIGKILL in place of the SIGTERM to the tool, as the out-of-memory
 *  killer would, and the tool hears of no stop. `how.doneRuns`, where given, is how many runs the
 *  progress file must show ended (`done`) before the driver sends either signal, so that a file
 *  the row wants finished at that moment is finished, whatever the machine's load.
 *  `how.deadline`, where given, runs the tool with that many reruns and that `--deadline`, the
 *  progress file read every 100 ms; a caller that leaves the stop to the tool passes a mark that
 *  never comes, so the driver sends its SIGTERM only once the tool has ended, to no process. */
async function stoppedLeg(
  directory: string,
  files: Readonly<Record<string, string>>,
  marks: readonly string[],
  bounds: { readonly graceMs: number; readonly namesMs: number },
  how: {
    readonly hold?: { readonly preload: string; readonly release: string };
    readonly killFrom?: string;
    readonly doneRuns?: number;
    readonly deadline?: { readonly reruns: number; readonly seconds: number };
  } = {}
): Promise<StoppedLeg> {
  const { hold, killFrom, doneRuns, deadline } = how;
  const tools = join(directory, "e2e", "tools");
  const rows = join(directory, "e2e", "__tests__");
  mkdirSync(tools, { recursive: true });
  mkdirSync(rows, { recursive: true });
  for (const name of ["unit-repeat.ts", "unit-repeat-progress.ts"]) {
    copyFileSync(fileURLToPath(new URL(`../tools/${name}`, import.meta.url)), join(tools, name));
  }
  await Bun.write(
    join(directory, "package.json"),
    `${JSON.stringify({ name: "stopped-leg", private: true, scripts: { "test:harness": "bun test --parallel=2 --timeout 60000" } })}\n`
  );
  for (const [name, text] of Object.entries(files)) await Bun.write(join(rows, name), text);
  const out = join(directory, "out");
  const driver =
    leftBehind +
    'capable || exit 2; "$@" & tool=$!; ' +
    'seen "$tool" || { echo "left behind: unknown: the driver\'s own children do not list the tool $tool"; kill -KILL "$tool" 2>/dev/null; exit 2; }; ' +
    'dones() { local n=0 line; [ -e "$PROGRESS" ] || { echo 0; return; }; ' +
    'while IFS= read -r line; do case $line in *\'"event":"done"\'*) n=$((n + 1)) ;; esac; done <"$PROGRESS"; echo "$n"; }; ' +
    'ready() { while IFS= read -r m; do [ -e "$m" ] || return 1; done <<<"$MARKS"; [ -z "$DONE_RUNS" ] || [ "$(dones)" -ge "$DONE_RUNS" ]; }; ' +
    'until ready || ! kill -0 "$tool" 2>/dev/null; do sleep 0.05; done; ' +
    'if [ -n "$KILL_FROM" ]; then kill -KILL "$(cat "$KILL_FROM")" 2>/dev/null; else kill -TERM "$tool" 2>/dev/null; fi; ' +
    'if [ -n "$RELEASE" ]; then : >"$RELEASE"; fi; wait "$tool"; code=$?; count; exit "$code"';
  const { code, stdout, stderr } = await runBounded({
    argv: [
      ...asSubreaper(),
      "bash",
      "-c",
      driver,
      "driver",
      process.execPath,
      ...(hold === undefined ? [] : ["--preload", hold.preload]),
      join(tools, "unit-repeat.ts"),
      "--lane",
      "harness",
      "--reruns",
      String(deadline?.reruns ?? 2),
      ...(deadline === undefined ? [] : ["--deadline", String(deadline.seconds)]),
      "--seed",
      String(SEED),
      "--out",
      out,
    ],
    bound: "stoppedLeg",
    cwd: directory,
    env: {
      HOME: directory,
      PATH: process.env.PATH ?? "",
      TMPDIR: tmpdir(),
      GITHUB_ACTIONS: "true",
      MARKS: marks.join("\n"),
      RELEASE: hold?.release ?? "",
      KILL_FROM: killFrom ?? "",
      DONE_RUNS: doneRuns === undefined ? "" : String(doneRuns),
      PROGRESS: join(out, "progress.jsonl"),
      DISPATCH_UNIT_REPEAT_STOP_GRACE_MS: String(bounds.graceMs),
      DISPATCH_UNIT_REPEAT_NAMES_BOUND_MS: String(bounds.namesMs),
      ...(deadline === undefined ? {} : { DISPATCH_UNIT_REPEAT_PROJECTION_MS: "100" }),
    },
    from: import.meta.url,
  });
  // What the leg left is read first: a driver that could not tell fails here with its reason,
  // before a report it may never have let the tool write.
  const left = leftOf(stdout, stderr);
  return {
    code,
    stdout,
    report: JSON.parse(readFileSync(join(out, "report.json"), "utf8")),
    left,
  };
}

/** A row that writes `mark` and then spins without yielding, which no timer of Bun's ends. */
function spinningRow(row: string, mark: string): string {
  return `test(${JSON.stringify(row)}, () => {\n  writeFileSync(${JSON.stringify(mark)}, "");\n  for (;;) {}\n});\n`;
}

const spinningHead = `import { afterAll, test } from "bun:test";\nimport { writeFileSync } from "node:fs";\n\n`;

driverRow(
  "a leg stopped while rows never end names each of them and exits 1",
  async () => {
    // The lie: the leg that reaches its deadline is ended from outside and names nothing, as
    // three web-cold legs did at their two-minute budget. Here the tool itself, on a copy of the
    // package with two files whose rows spin without yielding, gets the SIGTERM `timeout` sends
    // at the deadline, once both rows have begun. Both workers are in a row at that moment
    // whatever the machine's load: an earlier form of this row stopped the leg while a file of
    // passing rows could still be running or not, and failed 6 of 120 runs in the harness legs of
    // runs 44751162563 and 44751677485 when that file's worker was still in it. The row sets both
    // of the tool's stop bounds to 120 s, past its driver's own `stoppedLeg` bound of 90 s, so
    // that neither decides its verdict: a review held the names run 25 s and Bun's end 15 s under
    // the tool's defaults, and the row failed on what each bound then cut short.
    const directory = scratch();
    const marks = [join(directory, "spins-began"), join(directory, "beside-began")];
    const { code, stdout, report, left } = await stoppedLeg(
      directory,
      {
        "spins.test.ts": `${spinningHead}test("before the spin", () => {});\n${spinningRow("spins for ever", marks[0])}test("after the spin", () => {});\n`,
        "beside.test.ts": `${spinningHead}${spinningRow("spins beside it", marks[1])}`,
      },
      marks,
      { graceMs: 120_000, namesMs: 120_000 }
    );
    expect(code).toBe(1);
    expect(report.stop?.cause).toEqual({ by: "signal", signal: "SIGTERM" });
    const running = [...(report.stop?.running ?? [])].sort((one, other) =>
      one.file.localeCompare(other.file)
    );
    expect(running).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/beside.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowName: "spins beside it",
      }),
      expect.objectContaining({
        file: "e2e/__tests__/spins.test.ts",
        run: 1,
        place: "row",
        rowName: "spins for ever",
      }),
    ]);
    // Bun's own `(worker crashed)` testcase for each file the stop ended says the stop came
    // before its results: the report names the file so, and makes no failing row of it.
    expect(report.failingRows).toEqual([]);
    expect([...(report.stop?.unreported ?? [])].sort()).toEqual([
      "e2e/__tests__/beside.test.ts",
      "e2e/__tests__/spins.test.ts",
    ]);
    expect(kinds(report)).toEqual(["stopped"]);
    expect(report.stop?.bunEnd?.killed).toBe(false);
    expect(stdout).toMatch(
      /^::error file=packages\/dispatch\/e2e\/__tests__\/spins\.test\.ts,title=Running when the leg was stopped::e2e\/__tests__\/spins\.test\.ts: in row [1-3], "spins for ever", or a hook after it, of run 1 of 2, /m
    );
    expect(stdout).toMatch(
      /^::error file=packages\/dispatch\/e2e\/__tests__\/beside\.test\.ts,title=Running when the leg was stopped::e2e\/__tests__\/beside\.test\.ts: in row 1, "spins beside it", or a hook after it, of run 1 of 2, /m
    );
    expect(left).toEqual([]);
    // The record of where each file was stays beside the report.
    expect(readFileSync(join(directory, "out", "progress.jsonl"), "utf8")).toContain(
      '"event":"start"'
    );
  },
  rowLimit("stoppedLeg")
);

driverRow(
  "a names run that hangs in an afterAll is ended once it has printed the row's name, with its whole process group, and leaves no process behind",
  async () => {
    // The lie: the tool kills only the `bun run` it started, so Bun's test process and its worker
    // live on after the tool exits, spinning at full CPU with init as their parent; or it waits
    // for a names run that hangs in a hook after printing the name it needs, so a clock decides
    // whether the name is read. Here the leg's one file ends its row and then spins in its
    // afterAll, so the run that reads its rows' names, which still runs the file's hooks, prints
    // the row's name and then spins there too. The tool must end that run once it has read the
    // name, whatever the machine's load. Both bounds are past the row's own, so neither decides.
    const directory = scratch();
    const mark = join(directory, "hook-began");
    const { code, report, left } = await stoppedLeg(
      directory,
      {
        "hook.test.ts": `${spinningHead}test("ends before its hook", () => {});\nafterAll(() => {\n  writeFileSync(${JSON.stringify(mark)}, "");\n  for (;;) {}\n});\n`,
      },
      [mark],
      { graceMs: 120_000, namesMs: 120_000 }
    );
    expect(code).toBe(1);
    expect(report.stop?.running).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/hook.test.ts",
        run: 1,
        place: "after-row",
        rowsBegun: 1,
        rowName: "ends before its hook",
        nameUnread: null,
      }),
    ]);
    expect(report.stop?.namesRuns["e2e/__tests__/hook.test.ts"]).toEqual(
      expect.objectContaining({ boundMs: 120_000, killed: false, read: true })
    );
    expect(report.stop?.bunEnd?.killed).toBe(false);
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

driverRow(
  "a names run that never prints the row's name is killed at its bound with its whole process group",
  async () => {
    // The lie: a names run that hangs before it prints a name runs on past the tool, or keeps
    // the report waiting. Here the leg's one file spins in its own code in the names run alone
    // (the tool marks that run with DISPATCH_UNIT_REPEAT_NAMES_ONLY), so that run can never
    // print the row's name, and only its 2 s bound ends it, whatever the machine's load.
    const directory = scratch();
    const mark = join(directory, "row-began");
    const { code, report, left } = await stoppedLeg(
      directory,
      {
        "never.test.ts": `${spinningHead}if (process.env.DISPATCH_UNIT_REPEAT_NAMES_ONLY === "1") {\n  for (;;) {}\n}\n${spinningRow("spins in the leg", mark)}`,
      },
      [mark],
      { graceMs: 120_000, namesMs: 2_000 }
    );
    expect(code).toBe(1);
    expect(report.stop?.running).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/never.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowName: null,
        nameUnread:
          "the run that reads its rows' names was killed at its 2 s bound and printed no row of it",
      }),
    ]);
    expect(report.stop?.namesRuns["e2e/__tests__/never.test.ts"]).toEqual(
      expect.objectContaining({ boundMs: 2_000, killed: true, read: false })
    );
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

/** A preload of the tool's own process that holds it between Bun's end and its report: at the
 *  tool's first read of bun.log, which comes once Bun has ended, it writes `mark` and waits until
 *  `release` exists, which the driver writes once it has sent its SIGTERM. Wrapping the module's
 *  `readFileSync` reaches the tool's own import of it (measured on Bun 1.4.4). The wait is
 *  bounded by the row's own bound, which ends the driver and the tool with it. */
function holdsTheReport(mark: string, release: string): string {
  return (
    'const fs = require("node:fs");\n' +
    "const read = fs.readFileSync;\n" +
    "let held = false;\n" +
    "fs.readFileSync = function (path, ...rest) {\n" +
    '  if (!held && String(path).endsWith("/bun.log")) {\n' +
    "    held = true;\n" +
    `    fs.writeFileSync(${JSON.stringify(mark)}, "");\n` +
    `    while (!fs.existsSync(${JSON.stringify(release)})) Bun.sleepSync(20);\n` +
    "  }\n" +
    "  return read.call(this, path, ...rest);\n" +
    "};\n"
  );
}

driverRow(
  "a stop that comes after Bun has ended, while the tool writes its report, is named in the report",
  async () => {
    // The lie: the tool stops listening for the deadline's SIGTERM once Bun has ended, so a
    // SIGTERM that lands while it writes its report ends it at once, with no report, and the
    // step fails as a nameless timeout. A review of bf15b119a9 found that window. Here a preload
    // in the tool's own process holds the tool at its read of bun.log, after Bun has ended and
    // before the report is written, until the driver has sent the SIGTERM. The leg's one row
    // ends by itself, so Bun's results are whole, and the report must keep them and name the
    // stop beside them.
    const directory = scratch();
    const mark = join(directory, "report-held");
    const release = join(directory, "report-released");
    const preload = join(directory, "holds-the-report.js");
    await Bun.write(preload, holdsTheReport(mark, release));
    const { code, stdout, report, left } = await stoppedLeg(
      directory,
      { "ends.test.ts": 'import { test } from "bun:test";\n\ntest("ends by itself", () => {});\n' },
      [mark],
      { graceMs: 120_000, namesMs: 120_000 },
      { hold: { preload, release } }
    );
    expect(code).toBe(1);
    expect(report.stop).toEqual(
      expect.objectContaining({
        cause: { by: "signal", signal: "SIGTERM" },
        afterBun: true,
        running: [],
        unreported: [],
        bunEnd: null,
      })
    );
    expect(report.testcases).toEqual({ passed: 2, failed: 0, skipped: 0 });
    expect(report.failingRows).toEqual([]);
    expect(kinds(report)).toEqual(["stopped"]);
    expect(stdout).toMatch(
      /^unit-repeat: SIGTERM after [0-9.]+ s, after Bun had ended by itself: the report names the stop$/m
    );
    expect(stdout).toMatch(
      new RegExp(
        "^::error title=Failure outside any test::The leg was stopped by SIGTERM after [0-9.]+ s, " +
          "after Bun had ended by itself, while the tool wrote this report: no test file was " +
          `running, and every result Bun wrote stands\\. \\(seed ${SEED}\\)$`,
        "m"
      )
    );
    expect(readFileSync(join(directory, "out", "report.md"), "utf8")).toContain(
      "### The leg was stopped after Bun had ended, and no test file was running"
    );
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

/** A test file of one row that writes the pid `of` gives into `pidFile`, whole, and then spins
 *  without yielding: `process.pid` for its worker, `process.ppid` for Bun's test process. Bun
 *  1.4.4 under `--parallel=2` runs a lane of one file in its test process itself, and starts
 *  workers (`bun test --test-worker`) only for two files or more (measured on 2026-11-21), so a
 *  row that kills one puts `besideIt` beside it. */
function killedRow(pidFile: string, of: "process.pid" | "process.ppid"): string {
  const written = `${pidFile}.writing`;
  return (
    'import { test } from "bun:test";\n' +
    'import { renameSync, writeFileSync } from "node:fs";\n\n' +
    'test("is killed", () => {\n' +
    `  writeFileSync(${JSON.stringify(written)}, String(${of}));\n` +
    `  renameSync(${JSON.stringify(written)}, ${JSON.stringify(pidFile)});\n` +
    "  for (;;) {}\n" +
    "});\n"
  );
}

/** The second file of a lane whose row kills a worker or Bun's test process. */
const besideIt = 'import { test } from "bun:test";\n\ntest("beside it", () => {});\n';

driverRow(
  "a worker killed in a row names its file and row, and the progress file stays",
  async () => {
    // The lie: a worker killed from outside Bun, as the out-of-memory killer kills one, leaves
    // only Bun's "(worker crashed)" testcase: the row it was in is named nowhere, and the tool
    // deletes the progress file that records it. Here the row writes its worker's pid and spins;
    // the driver sends that worker a SIGKILL, and the tool no signal at all.
    const directory = scratch();
    const pid = join(directory, "worker-pid");
    const { code, stdout, report, left } = await stoppedLeg(
      directory,
      { "killed.test.ts": killedRow(pid, "process.pid"), "beside.test.ts": besideIt },
      [pid],
      { graceMs: 120_000, namesMs: 120_000 },
      { killFrom: pid }
    );
    expect(code).toBe(1);
    expect(report.stop).toBeNull();
    expect(report.died).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/killed.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowName: "is killed",
      }),
    ]);
    expect(kinds(report)).toContain("worker-died");
    // Bun's own testcase of the file is folded into the place the worker died in.
    expect(report.failingRows).toEqual([]);
    expect(stdout).toMatch(
      /^::error file=packages\/dispatch\/e2e\/__tests__\/killed\.test\.ts,title=Running when its worker died::e2e\/__tests__\/killed\.test\.ts: in row 1, "is killed", or a hook after it, of run 1 of 2, /m
    );
    expect(readFileSync(join(directory, "out", "progress.jsonl"), "utf8")).toContain(
      '"event":"start"'
    );
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

driverRow(
  "Bun's test process killed in a row names the file and row its worker was in",
  async () => {
    // The lie: when Bun's test process itself is killed from outside, Bun writes no junit file,
    // and the report says only that: no file and no row is named, and the progress file that
    // records the row is deleted. Here the row writes its parent's pid, Bun's test process, and
    // spins; the driver sends that process a SIGKILL, and the tool no signal at all.
    //
    // Killing Bun's test process ends every worker, so each file a worker was still in is cut
    // short, and the report names it: beside.test.ts too, as "loading", where its worker had not
    // ended it yet, which a loaded CI runner showed. The driver waits until beside.test.ts has
    // ended both its runs (two `done` lines; killed.test.ts never ends its first), so the one file
    // cut short is the killed one, and the row holds the report to name exactly that file: it
    // fails on a file the tool leaves out and on a finished file the tool names.
    const directory = scratch();
    const pid = join(directory, "test-process-pid");
    const { code, report, left } = await stoppedLeg(
      directory,
      { "killed.test.ts": killedRow(pid, "process.ppid"), "beside.test.ts": besideIt },
      [pid],
      { graceMs: 120_000, namesMs: 120_000 },
      { killFrom: pid, doneRuns: 2 }
    );
    expect(code).toBe(1);
    expect(report.stop).toBeNull();
    expect(report.died).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/killed.test.ts",
        run: 1,
        place: "row",
        rowsBegun: 1,
        rowName: "is killed",
      }),
    ]);
    expect(kinds(report)).toContain("worker-died");
    expect(kinds(report)).toContain("junit-unreadable");
    expect(readFileSync(join(directory, "out", "progress.jsonl"), "utf8")).toContain(
      '"event":"start"'
    );
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

/** The deadline the cancelled step runs under. It only ends a leg whose SIGINT never reached the
 *  tool: the row sends that SIGINT once its row has begun, which took under 1 s on the dev box at
 *  a load of about 1,500 (2026-11-21), so 40 s is far past it, and the deadline plus the stop's
 *  own work stays inside the 90 s `stoppedLeg` bound that the step's driver runs under. */
const CANCELLED_DEADLINE_SECONDS = 40;

driverRow(
  "a step the run cancels names its running row, as GitHub's runner signals it",
  async () => {
    // The lie: a leg that GitHub cancels, or ends at its step budget, is ended from outside and
    // names nothing. GitHub's runner (actions/runner, ProcessInvoker.cs, SendSignal) sends SIGINT
    // to the step's top process alone, then SIGTERM 7.5 s later, then kills it 2.5 s after that.
    // That top process is the bash that runs the step's script file, which passes no signal on
    // to a child it waits for, so the tool heard nothing until its deadline. Here the workflow's
    // own step text runs from a script file under `bash -e`, as the runner runs it, over a copy
    // of the package whose one row spins, and the driver sends SIGINT to that bash alone once the
    // row has begun. The report must name the SIGINT and the row, well before the deadline.
    const directory = scratch();
    const mark = join(directory, "row-began");
    const rows = join(directory, "e2e", "__tests__");
    const tools = join(directory, "e2e", "tools");
    mkdirSync(tools, { recursive: true });
    mkdirSync(rows, { recursive: true });
    for (const name of ["unit-repeat.ts", "unit-repeat-progress.ts"]) {
      copyFileSync(fileURLToPath(new URL(`../tools/${name}`, import.meta.url)), join(tools, name));
    }
    const { scripts } = JSON.parse(
      readFileSync(fileURLToPath(new URL("../../package.json", import.meta.url)), "utf8")
    ) as { scripts: Record<string, string> };
    await Bun.write(
      join(directory, "package.json"),
      `${JSON.stringify({ name: "cancelled-step", private: true, scripts: { "test:repeat": scripts["test:repeat"], "test:harness": scripts["test:harness"], "build:contracts": "true" } })}\n`
    );
    await Bun.write(join(rows, "spins.test.ts"), `${spinningHead}${spinningRow("spins", mark)}`);
    const workflow = Bun.YAML.parse(
      readFileSync(
        fileURLToPath(
          new URL("../../../../.github/workflows/dispatch-unit-repeat.yaml", import.meta.url)
        ),
        "utf8"
      )
    ) as { jobs: { repeat: { steps: { name?: string; run?: string }[] } } };
    const step = workflow.jobs.repeat.steps.find((each) => each.name?.startsWith("Run the lane"));
    const text = (step?.run ?? "")
      .replaceAll(`\${{ matrix.lane }}`, "harness")
      .replaceAll(`\${{ matrix.reruns }}`, "2")
      .replaceAll(`\${{ matrix.deadline_seconds }}`, String(CANCELLED_DEADLINE_SECONDS));
    expect(text).toContain("bun run test:repeat");
    expect(text).not.toContain("${{");
    await Bun.write(join(directory, "step.sh"), `${text}\n`);
    const runner = join(directory, "runner");
    mkdirSync(runner);
    // `set -m`, so that the step's bash runs as the runner starts it, with SIGINT not ignored as
    // a shell ignores it for a job it puts in the background with no job control. The driver runs
    // as its tree's subreaper, and lists what the step left once it has ended (`leftBehind`).
    const driver =
      leftBehind +
      "capable || exit 2; set -m; bash -e step.sh & step=$!; set +m; " +
      'seen "$step" || { echo "left behind: unknown: the driver\'s own children do not list the step $step"; kill -KILL -- "-$step" 2>/dev/null; exit 2; }; ' +
      'until [ -e "$MARK" ] || ! kill -0 "$step" 2>/dev/null; do sleep 0.05; done; ' +
      'kill -INT "$step" 2>/dev/null; wait "$step"; code=$?; count; exit "$code"';
    const { code, stdout, stderr } = await runBounded({
      argv: [...asSubreaper(), "bash", "-c", driver],
      bound: "stoppedLeg",
      cwd: directory,
      env: {
        HOME: directory,
        PATH: process.env.PATH ?? "",
        TMPDIR: tmpdir(),
        GITHUB_ACTIONS: "true",
        CI: "true",
        RUNNER_TEMP: runner,
        MARK: mark,
      },
      from: import.meta.url,
    });
    // What the step left is read first, so a driver that could not tell fails with its reason.
    const left = leftOf(stdout, stderr);
    const report = JSON.parse(
      readFileSync(join(runner, "unit-repeat", "report.json"), "utf8")
    ) as Report;
    expect(report.stop?.cause).toEqual({ by: "signal", signal: "SIGINT" });
    expect(report.stop?.running).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/spins.test.ts",
        place: "row",
        rowName: "spins",
      }),
    ]);
    expect(stdout).toMatch(
      /^::error file=packages\/dispatch\/e2e\/__tests__\/spins\.test\.ts,title=Running when the leg was stopped::e2e\/__tests__\/spins\.test\.ts: in row 1, "spins", or a hook after it, of run 1 of 2, [0-9.]+ s since it began, when SIGINT stopped the leg/m
    );
    // The step ends on the tool's own exit, not on the deadline's 124.
    expect(code).toBe(1);
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

/** A test file of one row that sleeps `ms` in each run, so no run of it takes less. The tool times
 *  each run on the real clock the progress file writes, so the planted run must take real time;
 *  the sleep is a floor and no guess, since load only lengthens a run and so only moves its
 *  projection further past a deadline under the floor. */
function sleepsEachRun(ms: number): string {
  return `import { test } from "bun:test";\n\ntest("sleeps ${ms} ms", async () => {\n  await Bun.sleep(${ms});\n});\n`;
}

driverRow(
  "a leg whose file's ended runs project its runs past the deadline is stopped then, naming the file",
  async () => {
    // The lie: a leg runs on to its deadline for a file whose first run already showed that its
    // runs cannot end by it, every row passing, and names only the row that happened to be
    // running. Here the package's one file, whose one row sleeps 1 s, runs 1,000 times under a
    // deadline of 600 s: its runs take at least 1,000 s, so once one
    // has ended they project past the deadline whatever the machine's load. The tool must stop
    // the leg then, long before the deadline: a tool that waited for the deadline, or never
    // stopped, runs past this driver's own 90 s bound and fails the row there. No signal reaches
    // the tool: the driver's mark never comes.
    const directory = scratch();
    const { code, stdout, report, left } = await stoppedLeg(
      directory,
      { "slow.test.ts": sleepsEachRun(1000) },
      [join(directory, "never")],
      { graceMs: 120_000, namesMs: 120_000 },
      { deadline: { reruns: 1000, seconds: 600 } }
    );
    expect(code).toBe(1);
    const cause = report.stop?.cause;
    if (cause?.by !== "projection")
      throw new Error(`the leg was not stopped by the projection: ${JSON.stringify(cause)}`);
    expect(cause.deadlineSeconds).toBe(600);
    const { overruns } = cause;
    expect(overruns).toEqual([
      expect.objectContaining({
        file: "e2e/__tests__/slow.test.ts",
        reproduce: `bun run test:harness e2e/__tests__/slow.test.ts --seed=${SEED} --rerun-each=1000`,
      }),
    ]);
    const [overrun] = overruns;
    // The projection rests on ended runs alone, each at least the row's 1 s.
    expect(overrun.runsEnded).toBeGreaterThanOrEqual(1);
    expect(overrun.runsEnded).toBeLessThan(1000);
    expect(overrun.fastestSeconds).toBeGreaterThanOrEqual(1);
    expect(overrun.projectedSeconds).toBeGreaterThan(600);
    const running = report.stop?.running ?? [];
    expect(running).toHaveLength(1);
    const errors = stdout.split("\n").filter((line) => line.startsWith("::error"));
    const fileErrors = errors.filter((line) => line.startsWith("::error file=packages/dispatch/"));
    expect(fileErrors).toHaveLength(overruns.length + running.length);
    const expectedFiles = [overrun, ...running];
    for (const [index, file] of expectedFiles.entries()) {
      expect(fileErrors[index]).toStartWith(`::error file=packages/dispatch/${file.file},title=`);
      expect(fileErrors[index]).toContain(file.reproduce);
      expect(fileErrors[index]).toMatch(/,title=.+::/);
    }
    const titles = fileErrors.map((line) => /,title=(.+?)::/.exec(line)?.[1]);
    expect(titles[0]).not.toBe(titles[1]);
    const firstFileError = errors.indexOf(fileErrors[0]);
    expect(firstFileError).toBeGreaterThan(0);
    expect(errors[firstFileError - 1]).toStartWith("::error title=");

    const text = readFileSync(join(directory, "out", "report.md"), "utf8");
    const projectionHeading = /^### .*projected past the deadline$/m.exec(text);
    expect(projectionHeading).not.toBeNull();
    const projectionStart = projectionHeading?.index ?? -1;
    const afterHeading = projectionStart + (projectionHeading?.[0].length ?? 0);
    const nextHeading = /^### /m.exec(text.slice(afterHeading));
    expect(nextHeading).not.toBeNull();
    const projectionEnd = afterHeading + (nextHeading?.index ?? 0);
    const projectionSection = text.slice(projectionStart, projectionEnd);
    expect(projectionSection).toContain("#### `e2e/__tests__/slow.test.ts`");
    expect(projectionSection).toContain(overrun.reproduce);
    const stoppedHeading = /^### .*stopped.*$/m.exec(text);
    expect(stoppedHeading).not.toBeNull();
    expect(projectionStart).toBeLessThan(stoppedHeading?.index ?? -1);
    expect(kinds(report)).toEqual(["stopped"]);
    expect(report.failingRows).toEqual([]);
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

driverRow(
  "a leg whose files' runs can all end by the deadline is never stopped by the projection",
  async () => {
    // The lie: the projection stops a leg that would have passed in time. Here the same file runs
    // 3 times under a deadline of 600 s: its runs project far inside it, and the leg ends by
    // itself with every row passing and no stop.
    const directory = scratch();
    const { code, report, left } = await stoppedLeg(
      directory,
      { "slow.test.ts": sleepsEachRun(1000), "quick.test.ts": passes },
      [join(directory, "never")],
      { graceMs: 120_000, namesMs: 120_000 },
      { deadline: { reruns: 3, seconds: 600 } }
    );
    expect(report.stop).toBeNull();
    expect(report.testcases).toEqual({ passed: 9, failed: 0, skipped: 3 });
    expect(code).toBe(0);
    expect(left).toEqual([]);
  },
  rowLimit("stoppedLeg")
);

/** A stub `/proc` of one driver's tree for `leftBehind`, at `directory`: the driver `9000001`,
 *  and below it processes that ended (Z), are ending (PF_EXITING), were killed (SIGKILL in
 *  `ShdPnd`), were left (no mark), and one more below the one left. Each pid is past Linux's
 *  largest, 4194304, so the kill `count` sends a process it names left reaches nothing. `status`
 *  is what each process's status file holds, past its `Name:` line, or null for a file with no
 *  `ShdPnd:` line; the driver's own is `driver`. */
function stubTree(
  directory: string,
  status: { readonly driver: string | null; readonly below: string | null }
): void {
  const processes: [
    pid: number,
    state: string,
    flags: number,
    shd: string | null,
    kids: number[],
  ][] = [
    [9_000_001, "S", 0, status.driver, [9_000_002, 9_000_003, 9_000_004, 9_000_005]],
    [9_000_002, "Z", 0, "0000000000000000", []],
    [9_000_003, "R", 4, "0000000000000000", []],
    [9_000_004, "R", 0, "0000000000000100", []],
    [9_000_005, "S", 0, "0000000000000000", [9_000_006]],
    [9_000_006, "S", 0, status.below, []],
  ];
  for (const [pid, state, flags, shd, kids] of processes) {
    const task = join(directory, String(pid), "task", String(pid));
    mkdirSync(task, { recursive: true });
    writeFileSync(join(task, "children"), kids.map((kid) => `${kid} `).join(""));
    writeFileSync(
      join(directory, String(pid), "stat"),
      `${pid} (stub) ${state} 1 1 1 0 -1 ${flags} 0 0\n`
    );
    writeFileSync(
      join(directory, String(pid), "status"),
      `Name:\tstub\n${shd === null ? "" : `SigPnd:\t0000000000000000\nShdPnd:\t${shd}\n`}`
    );
    writeFileSync(join(directory, String(pid), "cmdline"), `stub\0${pid}\0`);
  }
}

bashRow(
  "the walk names each process left, and reads a status with no ShdPnd: line as unknown, not as gone",
  async () => {
    // The lie: under gVisor a process's status has no `ShdPnd:` line, and a walk that reads that
    // as gone counts 0 left whatever the leg left. Here `count` and `capable` read a stub tree,
    // so the row holds each case on any kernel.
    const run = async (stub: string, script: string) => {
      const { stdout } = await runBounded({
        argv: ["bash", "-c", `${leftBehind}${script}`],
        bound: "short",
        env: { PATH: process.env.PATH ?? "", PROC_ROOT: stub, WALK_ROOT: "9000001" },
        from: import.meta.url,
      });
      return stdout;
    };
    const directory = scratch();
    const marked = join(directory, "marked");
    stubTree(marked, { driver: "0000000000000000", below: "0000000000000000" });
    // The process ended, the one ending and the one killed are not left; the two unmarked are.
    expect(leftOf(await run(marked, "count"), "")).toEqual([
      "9000005 stub 9000005 ",
      "9000006 stub 9000006 ",
    ]);
    const unmarked = join(directory, "unmarked");
    stubTree(unmarked, { driver: "0000000000000000", below: null });
    const unknown = await run(unmarked, "count");
    expect(unknown).toContain("left behind: unknown: no ShdPnd: line in the status of 9000006\n");
    expect(() => leftOf(unknown, "")).toThrow("could not list what the leg left behind");
    const blind = join(directory, "blind");
    stubTree(blind, { driver: null, below: "0000000000000000" });
    expect(await run(blind, "capable || exit 2; echo capable")).toBe(
      `left behind: unknown: no ShdPnd: line in ${blind}/9000001/status\n`
    );
    // A process that ended while the walk read it: its status read empty, as a read after the
    // process is gone does (ESRCH), and its stat, read after, says Z. It is ended, not unknown.
    const ending = join(directory, "ending");
    stubTree(ending, { driver: "0000000000000000", below: null });
    writeFileSync(join(ending, "9000006", "status"), "");
    writeFileSync(join(ending, "9000006", "stat"), "9000006 (stub) Z 1 1 1 0 -1 0 0 0\n");
    expect(leftOf(await run(ending, "count"), "")).toEqual(["9000005 stub 9000005 "]);
    // A process whose status cannot be opened while its stat says it runs is not gone: the walk
    // cannot tell whether it was killed, and says so.
    const unread = join(directory, "unread");
    stubTree(unread, { driver: "0000000000000000", below: "0000000000000000" });
    rmSync(join(unread, "9000006", "status"));
    const unopened = await run(unread, "count");
    expect(unopened).toContain(`left behind: unknown: could not read ${unread}/9000006/status\n`);
    expect(() => leftOf(unopened, "")).toThrow("could not list what the leg left behind");
    // A stat that is there but does not read (here a directory, which reads as an error for root
    // too, as a file the reader may not read does) says nothing of whether the process ended.
    const unstat = join(directory, "unstat");
    stubTree(unstat, { driver: "0000000000000000", below: "0000000000000000" });
    rmSync(join(unstat, "9000006", "stat"));
    mkdirSync(join(unstat, "9000006", "stat"));
    const unstated = await run(unstat, "count");
    expect(unstated).toContain(`left behind: unknown: could not read ${unstat}/9000006/stat\n`);
    expect(() => leftOf(unstated, "")).toThrow("could not list what the leg left behind");
    // Mode 000 on a file, or 0600 on a directory, denies it to any reader but root, which reads
    // it anyway; so the two cases that need a denial hold where the denial holds.
    const denies = (path: string, mode: number, probe: string) => {
      chmodSync(path, mode);
      try {
        readFileSync(probe);
        return false;
      } catch {
        return true;
      }
    };
    // A children list that is there but does not open hides every process below it.
    const hidden = join(directory, "hidden");
    stubTree(hidden, { driver: "0000000000000000", below: "0000000000000000" });
    const list = join(hidden, "9000005", "task", "9000005", "children");
    if (denies(list, 0o000, list)) {
      const behind = await run(hidden, "count");
      expect(behind).toContain(`left behind: unknown: could not read ${list}\n`);
      expect(() => leftOf(behind, "")).toThrow("could not list what the leg left behind");
    }
    chmodSync(list, 0o644);
    // So does one that opens and then fails to read (here a directory, whose read fails with
    // EISDIR for root too, as a read the kernel fails with ENOMEM would).
    const unlisted = join(directory, "unlisted");
    stubTree(unlisted, { driver: "0000000000000000", below: "0000000000000000" });
    const opened = join(unlisted, "9000005", "task", "9000005", "children");
    rmSync(opened);
    mkdirSync(opened);
    const unlistedRun = await run(unlisted, "count");
    expect(unlistedRun).toContain(`left behind: unknown: could not read ${opened}\n`);
    expect(() => leftOf(unlistedRun, "")).toThrow("could not list what the leg left behind");
    // A pid's directory that the reader may not search: its files do not read, and that is no
    // sign that the process ended.
    const unsearched = join(directory, "unsearched");
    stubTree(unsearched, { driver: "0000000000000000", below: "0000000000000000" });
    const pidDirectory = join(unsearched, "9000006");
    if (denies(pidDirectory, 0o600, join(pidDirectory, "stat"))) {
      const behind = await run(unsearched, "count");
      expect(behind).toContain(
        `left behind: unknown: could not read ${pidDirectory}/task ${pidDirectory}/status\n`
      );
      expect(() => leftOf(behind, "")).toThrow("could not list what the leg left behind");
    }
    chmodSync(pidDirectory, 0o755);
    // A process the first walk did not find, as the children of a process that ended during it
    // move to the driver's list after the walk read that list, is counted from the next walk.
    // Here `walk` finds 9000006 from its second call on; `calls` is the stand-in's own count.
    const later =
      'calls=0; walk() { calls=$((calls + 1)); hidden=(); tree=(9000005); ((calls == 1)) || tree+=(9000006); }; count; echo "walk calls: $calls"';
    const laterRun = await run(marked, later);
    expect(leftOf(laterRun, "")).toEqual(["9000005 stub 9000005 ", "9000006 stub 9000006 "]);
    expect(laterRun).toEndWith("left behind: 2\nwalk calls: 3\n");
    // A tree that shows a new process at every walk is not counted: ten walks are judged, and
    // the eleventh, which still finds a new one, ends it.
    const growing =
      'calls=0; walk() { calls=$((calls + 1)); hidden=(); tree=($((9000100 + calls))); }; count; echo "walk calls: $calls"';
    expect(await run(marked, growing)).toBe(
      "left behind: unknown: the tree under 9000001 still changed after 10 walks\nwalk calls: 11\n"
    );
    // A walk cut at its bound, 12 reads of the driver's list, with processes still to read, has
    // not seen every process, and `count` does not end on it as on a whole walk. Here a stand-in
    // `children` gives the driver one more child at each read of its list, the same 12 at each
    // walk, so the second walk finds no process the first had not, and is cut too.
    const cut =
      'reads=0; children() { kids=""; [ "$1" = 9000001 ] || return 0; reads=$((reads + 1)); kids=$((9000300 + (reads - 1) % 12)); }; count; echo "reads of 9000001: $reads"';
    expect(await run(marked, cut)).toBe(
      "left behind: unknown: the last walk under 9000001 read the children of 9000001 12 times and still found processes it had not read\nreads of 9000001: 24\n"
    );
    // A status that reads no line while its stat says the process runs could not be read, as a
    // read that fails at once leaves it (`mapfile` returns 0 there); it is no status read whole.
    const blank = join(directory, "blank");
    stubTree(blank, { driver: "0000000000000000", below: "0000000000000000" });
    writeFileSync(join(blank, "9000006", "status"), "");
    const blanked = await run(blank, "count");
    expect(blanked).toContain(`left behind: unknown: could not read ${blank}/9000006/status\n`);
    expect(() => leftOf(blanked, "")).toThrow("could not list what the leg left behind");
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);

driverRow(
  "a status whose lines above ShdPnd: change width while it is read still shows that line",
  async () => {
    // The lie: the kernel writes a status anew at each seek, and a read builtin per line seeks
    // back after each line, so where a line above `ShdPnd:` changes width between two reads, a
    // walk that reads line by line reads `hdPnd:`: a process left, or the driver itself, reads as
    // unknown. Here each of 50 rounds starts four children whose `State` flips between S and R
    // all the time, as each waits 1 us at a time on a FIFO that never has data; `capable` reads
    // each one as its root, and `count` must list all four. On a development box a read per line
    // missed the line in 102 and 160 of 1,000 reads of four such children, and one `mapfile` in
    // none.
    const directory = scratch();
    const { stdout } = await runBounded({
      argv: [
        "bash",
        "-c",
        leftBehind +
          'mkfifo "$NEVER" || exit 2\n' +
          "for ((r = 0; r < 50; r++)); do\n" +
          '  kids=""\n' +
          '  for i in 1 2 3 4; do (exec 9<>"$NEVER"; while :; do read -t 0.000001 -u 9; done) & kids="$kids $!"; done\n' +
          "  for p in $kids; do root=$p capable; done\n" +
          '  count >"$COUNTED"\n' +
          '  while IFS= read -r line; do case $line in "left behind: "*) echo "$line" ;; esac; done <"$COUNTED"\n' +
          "  wait\n" +
          "done\n",
      ],
      bound: "short",
      env: {
        PATH: process.env.PATH ?? "",
        NEVER: join(directory, "never"),
        COUNTED: join(directory, "counted"),
      },
      from: import.meta.url,
    });
    expect(stdout.split("\n").filter(Boolean)).toEqual(
      Array.from({ length: 50 }, () => "left behind: 4")
    );
  },
  rowLimit("short")
);

driverRow(
  "a process whose parent ends while the walk reads the tree is still listed, and killed",
  async () => {
    // The lie: a process that ends hands its children to the driver, its subreaper, and a walk
    // that read the driver's list before that move and the ended process's list after it lists
    // neither, so a process the leg left reads as nothing left. Here the driver is a subreaper,
    // as in `stoppedLeg`, and each of 20 rounds starts ten subshells that each start a `sleep 30`
    // and end by themselves within 5 ms, while `count` reads the tree. `count` kills each
    // process it lists. Once the subshells are reaped, each sleep is a child of the driver, so a
    // sleep in the driver's own list that still runs, with no SIGKILL pending and not exiting, is
    // one `count` missed. The check reads a sleep's status before its stat, since a stat read
    // first can name a sleep that ends between the two reads: SIGKILL stands in the status from
    // the kill until the process is gone, so a status that reads nothing is a sleep that went. It
    // reads that status with a `mapfile` of its own, and no function of the driver under test but
    // `capable` and `count`, so it holds whatever that driver is: put main's driver back, and it
    // prints `missed:` lines. A status with no `ShdPnd:` line, or a driver's children list that
    // does not read, fails the row by name. On a development box main's one walk missed a sleep in
    // 146 of 300 such rounds, and this driver in none of 600.
    const directory = scratch();
    const check = `
capable || exit 2
mkfifo "$NEVER" || exit 2
for ((r = 0; r < 20; r++)); do
  for j in 1 2 3 4 5 6 7 8 9 10; do
    (sleep 30 & read -t "0.00$((RANDOM % 5))$((RANDOM % 10))" -u 9; exit 0) 9<>"$NEVER" &
  done
  count >"$COUNTED"
  wait
  c=unread; read -r c 2>/dev/null <"/proc/$$/task/$$/children"
  [ "$c" = unread ] && { echo "could not read /proc/$$/task/$$/children"; continue; }
  for p in $c; do
    s=(); mapfile -t s 2>/dev/null <"/proc/$p/status" || continue
    ((\${#s[@]})) || continue
    k=""; for l in "\${s[@]}"; do case $l in ShdPnd:*) k=\${l#ShdPnd:}; k=\${k//[[:space:]]/} ;; esac; done
    [ -n "$k" ] || { echo "no ShdPnd: line in /proc/$p/status"; continue; }
    ((0x$k & 0x100)) && continue
    stat=""; read -r stat 2>/dev/null <"/proc/$p/stat" || continue
    f=(\${stat##*) })
    [ "\${f[0]}" = Z ] && continue
    ((f[6] & 4)) && continue
    listed=no
    while IFS= read -r line; do case $line in "left: $p "*) listed=yes ;; esac; done <"$COUNTED"
    echo "missed: $p, which count listed: $listed"; kill -KILL "$p"
  done
done
echo "rounds: $r"
`;
    const { stdout } = await runBounded({
      argv: [...asSubreaper(), "bash", "-c", leftBehind + check],
      bound: "short",
      env: {
        PATH: process.env.PATH ?? "",
        NEVER: join(directory, "never"),
        COUNTED: join(directory, "counted"),
      },
      from: import.meta.url,
    });
    expect(stdout).toBe("rounds: 20\n");
  },
  rowLimit("short")
);

driverRow(
  "a process that has not begun to exit 1 s after its SIGKILL is not counted",
  async () => {
    // The lie: a process that SIGKILL stands for can still adopt orphans until it begins to
    // exit, so a count that ends while one has not begun could miss a child it adopts. Here a
    // stand-in `kill` sends no SIGKILL, so a sleep `count` kills never begins to exit, and
    // `count` waits its 1 s and says so. Each sleep is counted from once its command line reads
    // `sleep 3x`, since a fork reads as `bash -c` before its exec, and the exec sets `comm` before
    // the command line, which reads empty between the two.
    const run = async (script: string) => {
      const { stdout } = await runBounded({
        argv: [...asSubreaper(), "bash", "-c", leftBehind + script],
        bound: "short",
        env: { PATH: process.env.PATH ?? "" },
        from: import.meta.url,
      });
      return stdout;
    };
    const started = `became() { until mapfile -d '' -t a 2>/dev/null <"/proc/$1/cmdline" && [ "\${a[*]}" = "sleep $2" ]; do :; done; }
sleep 30 & s=$!; became "$s" 30
kill() { [ "$1" = -KILL ] && return 0; builtin kill "$@"; }
`;
    const stop = 'unset -f kill; kill -KILL "$s" "$second" 2>/dev/null\n';
    expect(await run(`${started}count\n${stop}`)).toMatch(
      /^left: (\d+) sleep 30 \nleft behind: unknown: \1 had not begun to exit 1 s after SIGKILL\n$/
    );
    // Each process has 1 s of its own: a sleep found 48 waits after the first is not named when
    // the first's 100 waits are up. Here a stand-in `walk` finds the second from its 50th call.
    const later = `sleep 31 & second=$!; became "$second" 31
calls=0; walk() { calls=$((calls + 1)); hidden=(); tree=("$s"); ((calls < 50)) || tree+=("$second"); }
`;
    expect(await run(`${started}${later}count\n${stop}`)).toMatch(
      /^left: (\d+) sleep 30 \nleft: \d+ sleep 31 \nleft behind: unknown: \1 had not begun to exit 1 s after SIGKILL\n$/
    );
    // Where the 10-walk bound ends the count, a sleep killed in the walk before has had no 1 s,
    // and is not named so. Here a stand-in `walk` finds a new pid past Linux's largest, which
    // reads as gone, at each call, and the sleep at its tenth.
    const growing =
      'calls=0; walk() { calls=$((calls + 1)); hidden=(); tree=($((9000100 + calls))); ((calls != 10)) || tree+=("$s"); }\n';
    expect(await run(`${started}${growing}count\n${stop}`)).toMatch(
      /^left: \d+ sleep 30 \nleft behind: unknown: the tree under \d+ still changed after 10 walks\n$/
    );
  },
  rowLimit("short", "short", "short")
);
