/** What `e2e/tools/shard-weights.ts` leaves on disk when it ends (`shardWeights`), with `gh`
 *  answered by a stand-in that lists two of main's runs and serves each one's merged report as a
 *  zip: with `--cache`, each report it read as `<run id>.json` and no `<run id>.zip`, whether the
 *  run succeeded or a zip failed to extract; without it, nothing, since the temporary directory it
 *  made is removed whether the run succeeded or failed. And the table it writes is the one
 *  `weightsOf` makes from those reports at the read time. */
import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";

import {
  type GhResult,
  type Reach,
  rowTimes,
  shardWeights,
  weightsOf,
} from "../tools/shard-weights";

const noUnzip = skipWithout("unzip");
/** The tool's `tmpdir()`, so the directory it makes without `--cache` is made here. */
const root = temporaryTmpdir("shard-weights-clean");
const directory = temporaryDirectories("clean-run", { root });

// A row that pins the clock (`setSystemTime`) and is ended by the command's guard never reaches
// its own `finally`, so the real clock comes back here too, before the next row.
afterEach(() => {
  setSystemTime();
});

/** A merged report of one file, `a.e2e.ts`, whose rows ran in `chromium` once each for the
 *  milliseconds given, in the fields `rowTimes` reads. */
function report(rows: Record<string, number>): string {
  return JSON.stringify({
    suites: [
      {
        specs: Object.entries(rows).map(([title, duration]) => ({
          file: "a.e2e.ts",
          tests: [{ projectName: "chromium", results: [{ duration, status: "passed" }] }],
          title,
        })),
        title: "a.e2e.ts",
      },
    ],
  });
}

/** Main's two runs the listing holds, newest first: each one's artifact, commit and report. */
const mainRuns = [
  {
    artifact: 9001,
    commit: "1111111111111111111111111111111111111111",
    report: report({ first: 1500, second: 4000 }),
    run: 101,
  },
  {
    artifact: 9002,
    commit: "2222222222222222222222222222222222222222",
    report: report({ first: 2500, second: 3000 }),
    run: 102,
  },
] as const;

type MainRun = (typeof mainRuns)[number];

/** A zip holding one file, `name` with `text`, stored (method 0) so no compressor is needed: its
 *  local header, the data, the central directory's one entry and the end record (PKWARE's
 *  APPNOTE.TXT, 4.3). */
function storedZip(name: string, text: string): Buffer {
  const path = Buffer.from(name);
  const data = Buffer.from(text);
  const crc = Bun.hash.crc32(data);
  const local = Buffer.alloc(30);
  local.writeUInt32LE(0x04034b50, 0);
  local.writeUInt16LE(20, 4); // the version needed to extract: 2.0
  local.writeUInt16LE(0x21, 12); // modified 1980-01-01, the format's first day
  local.writeUInt32LE(crc, 14);
  local.writeUInt32LE(data.length, 18);
  local.writeUInt32LE(data.length, 22);
  local.writeUInt16LE(path.length, 26);
  const central = Buffer.alloc(46);
  central.writeUInt32LE(0x02014b50, 0);
  central.writeUInt16LE(20, 4);
  central.writeUInt16LE(20, 6);
  central.writeUInt16LE(0x21, 14);
  central.writeUInt32LE(crc, 16);
  central.writeUInt32LE(data.length, 20);
  central.writeUInt32LE(data.length, 24);
  central.writeUInt16LE(path.length, 28);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length + path.length, 12);
  end.writeUInt32LE(local.length + path.length + data.length, 16);
  return Buffer.concat([local, path, data, central, path, end]);
}

/** A `gh` call that succeeded with `stdout`. */
function answered(stdout: string | Buffer): GhResult {
  return { status: 0, stderr: "", stdout: Buffer.from(stdout) };
}

/** The first page of the `dispatch-browser-report-1` artifacts, the one call the listing makes
 *  when the page holds fewer than a hundred. */
const listing =
  "repos/{owner}/{repo}/actions/artifacts?name=dispatch-browser-report-1&per_page=100&page=1";

/** The directories the tool made under the test's TMPDIR. */
function toolDirectories(): string[] {
  return readdirSync(root).filter((name) => name.startsWith("shard-weights-"));
}

/** A `gh` that lists `mainRuns` as main's runs and answers each one's zip with `zip(run)`, by
 *  default the run's report as a zip. It records each call, and the tool's directories under the
 *  test's TMPDIR at each zip call; any other call throws. */
function standIn(
  zip: (run: MainRun) => GhResult = (run) => answered(storedZip("report.json", run.report))
) {
  const calls: string[] = [];
  const atZip: string[][] = [];
  const gh: Reach["gh"] = (args) => {
    calls.push(args.join(" "));
    if (args.length === 2 && args[0] === "api") {
      if (args[1] === listing) {
        return answered(
          JSON.stringify({
            artifacts: mainRuns.map(({ artifact, commit, run }) => ({
              expired: false,
              id: artifact,
              workflow_run: { head_branch: "main", head_sha: commit, id: run },
            })),
            total_count: mainRuns.length,
          })
        );
      }
      const asked = mainRuns.find(
        ({ artifact }) => args[1] === `repos/{owner}/{repo}/actions/artifacts/${artifact}/zip`
      );
      if (asked !== undefined) {
        atZip.push(toolDirectories());
        return zip(asked);
      }
    }
    throw new Error(`the stand-in has no answer for gh ${args.join(" ")}`);
  };
  return { atZip, calls, gh };
}

/** Runs the tool with `args` through `gh`, writing its table into a directory of the test's own,
 *  with stderr held: its status, the table's path and the lines it printed. */
function runTool(args: readonly string[], gh: Reach["gh"]) {
  const table = join(directory("table"), "shard-weights.json");
  const printed = spyOn(console, "error").mockImplementation(() => {});
  try {
    const status = shardWeights(args, { gh, table });
    return { printed: printed.mock.calls.map((call) => call.join(" ")), status, table };
  } finally {
    printed.mockRestore();
  }
}

/** The directories the tool made while it ran, out of what `standIn` saw at its zip calls. */
function madeDuring(atZip: readonly string[][], before: readonly string[]): string[] {
  return [...new Set(atZip.flat())].filter((name) => !before.includes(name));
}

test.skipIf(noUnzip)(
  "with --cache, a run that succeeds keeps each report it read as <run id>.json and no zip",
  () => {
    const cache = directory("cache");
    const { status } = runTool(["--main", "2", "--cache", cache], standIn().gh);
    expect(status).toBe(0);
    expect(readdirSync(cache).sort()).toEqual(["101.json", "102.json"]);
    for (const { report, run } of mainRuns) {
      expect(readFileSync(join(cache, `${run}.json`), "utf8")).toBe(report);
    }
  }
);

test.skipIf(noUnzip)(
  "with --cache, a run whose zip fails to extract ends with status 1 and leaves no zip",
  () => {
    const cache = directory("cache");
    const { printed, status } = runTool(
      ["--main", "2", "--cache", cache],
      standIn((run) =>
        run.run === 102
          ? answered("these bytes are no zip")
          : answered(storedZip("report.json", run.report))
      ).gh
    );
    expect(status).toBe(1);
    expect(printed.at(-1)).toStartWith(`unzip -p ${join(cache, "102.zip")} report.json exited `);
    // The run read before the one that failed keeps its report; the failed one has none.
    expect(readdirSync(cache)).toEqual(["101.json"]);
  }
);

test.skipIf(noUnzip)(
  "with --cache, a zip left beside a cached report is gone after a run that reads that run",
  () => {
    const cache = directory("cache");
    const [cached] = mainRuns;
    writeFileSync(join(cache, `${cached.run}.json`), cached.report);
    writeFileSync(join(cache, `${cached.run}.zip`), "a zip an earlier version of the tool left");
    const { calls, gh } = standIn();
    const { status } = runTool(["--main", "2", "--cache", cache], gh);
    expect(status).toBe(0);
    // Run 101 was read from its cached report, not downloaded again.
    expect(calls).not.toContain(
      `api repos/{owner}/{repo}/actions/artifacts/${cached.artifact}/zip`
    );
    expect(readdirSync(cache).sort()).toEqual(["101.json", "102.json"]);
  }
);

test.skipIf(noUnzip)(
  "without --cache, the temporary directory the tool made is gone after a run that succeeds",
  () => {
    const before = toolDirectories();
    const { atZip, gh } = standIn();
    const { status } = runTool(["--main", "2"], gh);
    expect(status).toBe(0);
    const made = madeDuring(atZip, before);
    expect(made).toHaveLength(1);
    expect(existsSync(join(root, made[0] as string))).toBe(false);
  }
);

test("without --cache, the temporary directory the tool made is gone after a failed gh call", () => {
  const before = toolDirectories();
  const stderr =
    "HTTP 404: Not Found (https://api.github.com/repos/o/r/actions/artifacts/9001/zip)\n";
  const { atZip, gh } = standIn(() => ({ status: 1, stderr, stdout: Buffer.alloc(0) }));
  const { printed, status } = runTool(["--main", "2"], gh);
  expect(status).toBe(1);
  expect(printed.at(-1)).toBe(
    `gh api repos/{owner}/{repo}/actions/artifacts/9001/zip exited 1:\n${stderr}`
  );
  const made = madeDuring(atZip, before);
  expect(made).toHaveLength(1);
  expect(existsSync(join(root, made[0] as string))).toBe(false);
});

test.skipIf(noUnzip)(
  "without --cache, the temporary directory the tool made is gone after a zip fails to extract",
  () => {
    const before = toolDirectories();
    const { atZip, gh } = standIn(() => answered("these bytes are no zip"));
    const { status } = runTool(["--main", "2"], gh);
    expect(status).toBe(1);
    const made = madeDuring(atZip, before);
    expect(made).toHaveLength(1);
    expect(existsSync(join(root, made[0] as string))).toBe(false);
  }
);

test.skipIf(noUnzip)(
  "the table is the one weightsOf makes from the reports read, in the listing's order, at the read time",
  () => {
    const read = new Date("2026-12-01T12:00:00.000Z");
    setSystemTime(read);
    const ran = runTool(["--main", "2"], standIn().gh);
    setSystemTime();
    expect(ran.status).toBe(0);
    const weights = weightsOf(
      mainRuns.map(({ commit, report, run }) => ({
        commit,
        rows: rowTimes(JSON.parse(report)),
        run,
      })),
      read.toISOString(),
      "bun e2e/tools/shard-weights.ts --main 2"
    );
    expect(readFileSync(ran.table, "utf8")).toBe(`${JSON.stringify(weights, null, 2)}\n`);
  }
);
