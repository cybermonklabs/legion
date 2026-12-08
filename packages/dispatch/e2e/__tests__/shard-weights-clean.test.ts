/** What `e2e/tools/shard-weights.ts` reads, and what it leaves on disk when it ends
 *  (`shardWeights`), with its artifact names read off small workflow files of the test's own
 *  (`fixtures/shard-weights-workflows/`) and `gh` answered by a stand-in that lists main's runs
 *  under both names and serves each one's merged report as a zip: with `--cache`, each report it
 *  read as `<run id>.json` and no `<run id>.zip`, whether the run succeeded or a zip failed to
 *  extract; without it, nothing, since the temporary directory it made is removed whether the run
 *  succeeded or failed. And the table it writes is the one `weightsOf` makes from those reports at
 *  the read time. It reads both names' listings newest first by artifact id, one artifact for each
 *  of main's runs, and a run `--run` names under whichever name it has; a run with neither, and a
 *  workflow whose upload step is missing, end it before it downloads anything. */
import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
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

const withoutUnzip = skipWithout("unzip");
/** The tool's `tmpdir()`, so the directory it makes without `--cache` is made here. */
const root = temporaryTmpdir("shard-weights-clean");
const directory = temporaryDirectories("clean-run", { root });

// A row that pins the clock (`setSystemTime`) and throws before it is done would leave it pinned,
// so the real clock comes back here after every row.
afterEach(() => {
  setSystemTime();
});

/** The fixture workflow files, one directory for each set: `both` holds both upload steps, and
 *  `missing-step` lacks the merge job's. */
const workflowSets = fileURLToPath(new URL("./fixtures/shard-weights-workflows", import.meta.url));

/** The names `both`'s two upload steps give on a run's first attempt, which
 *  shard-weights-run.test.ts holds the tool's reading to: ci.yaml's, and the called workflow's. */
const ciName = "ci-merged-report-1";
const nightlyName = "nightly-browser-merged-report-1";

/** A merged report of one file, `a.e2e.ts`, whose rows ran in `chromium` once each for the
 *  milliseconds given, in the fields `rowTimes` reads. */
function reportOf(rows: Record<string, number>): string {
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

/** A run's merged report as the stand-in serves it: its artifact's id and whether it has expired,
 *  the name it was uploaded under, the branch and commit of the run, and the report. */
type ServedRun = {
  readonly artifact: number;
  readonly branch: string;
  readonly commit: string;
  readonly expired?: boolean;
  readonly name: string;
  readonly report: string;
  readonly run: number;
};

/** Main's two runs the listings hold, newest first, the order of GitHub's artifact ids: a merge
 *  group's run, which uploaded its report under ci.yaml's name, and a nightly, under its own. */
const mainRuns: readonly [ServedRun, ServedRun] = [
  {
    artifact: 9002,
    branch: "gh-readonly-queue/main/pr-1-1111111111111111111111111111111111111111",
    commit: "1111111111111111111111111111111111111111",
    name: ciName,
    report: reportOf({ first: 1500, second: 4000 }),
    run: 101,
  },
  {
    artifact: 9001,
    branch: "main",
    commit: "2222222222222222222222222222222222222222",
    name: nightlyName,
    report: reportOf({ first: 2500, second: 3000 }),
    run: 102,
  },
];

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
  return { status: 0, stderr: Buffer.alloc(0), stdout: Buffer.from(stdout) };
}

/** The first page of the artifacts named `name`, the one call a listing makes when the page holds
 *  fewer than a hundred. */
function listingOf(name: string): string {
  return `repos/{owner}/{repo}/actions/artifacts?name=${name}&per_page=100&page=1`;
}

/** A run's own artifacts under one name, the call `--run` makes for each name. */
const runListing = /^repos\/\{owner\}\/\{repo\}\/actions\/runs\/(\d+)\/artifacts\?name=(.+)$/;

/** The directories the tool made under the test's TMPDIR. */
function toolDirectories(): string[] {
  return readdirSync(root).filter((name) => name.startsWith("shard-weights-"));
}

/** A `gh` that lists the runs of `listed` under their names, newest first by artifact id as
 *  GitHub lists them, answers a run's own listing under a name with the runs of `named` that it
 *  holds, and answers the zip of each run of either with `zip(run)`, by default the run's report
 *  as a zip. It records each call, and the tool's directories under the test's TMPDIR at each zip
 *  call; any other call throws. */
function standIn({
  listed = mainRuns,
  named = [],
  zip = (run) => answered(storedZip("report.json", run.report)),
}: {
  readonly listed?: readonly ServedRun[];
  readonly named?: readonly ServedRun[];
  readonly zip?: (run: ServedRun) => GhResult;
} = {}) {
  const calls: string[] = [];
  const atZip: string[][] = [];
  const answerOf = (runs: readonly ServedRun[]) =>
    answered(
      JSON.stringify({
        artifacts: [...runs]
          .sort((a, b) => b.artifact - a.artifact)
          .map(({ artifact, branch, commit, expired, name, run }) => ({
            expired: expired ?? false,
            id: artifact,
            name,
            workflow_run: { head_branch: branch, head_sha: commit, id: run },
          })),
        total_count: runs.length,
      })
    );
  const gh: Reach["gh"] = (args) => {
    calls.push(args.join(" "));
    const [, path] = args;
    if (args.length === 2 && args[0] === "api" && path !== undefined) {
      const name = [ciName, nightlyName].find((each) => path === listingOf(each));
      if (name !== undefined) return answerOf(listed.filter((served) => served.name === name));
      const ofRun = runListing.exec(path);
      if (ofRun !== null) {
        return answerOf(
          named.filter((served) => served.run === Number(ofRun[1]) && served.name === ofRun[2])
        );
      }
      const asked = [...listed, ...named].find(
        ({ artifact }) => path === `repos/{owner}/{repo}/actions/artifacts/${artifact}/zip`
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

/** The calls of `calls` that download a zip. */
function zipCalls(calls: readonly string[]): string[] {
  return calls.filter((call) => call.endsWith("/zip"));
}

/** Runs the tool with `args` through `gh`, reading its artifact names from the fixture workflow
 *  files `from` and writing its table into a directory of the test's own, with stderr held: its
 *  status, the table's path and the lines it printed. */
function runTool(args: readonly string[], gh: Reach["gh"], from = join(workflowSets, "both")) {
  const table = join(directory("table"), "shard-weights.json");
  const printed = spyOn(console, "error").mockImplementation(() => {});
  try {
    const status = shardWeights(args, { gh, table, workflows: from });
    return { printed: printed.mock.calls.map((call) => call.join(" ")), status, table };
  } finally {
    printed.mockRestore();
  }
}

/** That `standIn` saw the tool make one directory while it ran, and that it is gone now. */
function expectMadeAndRemoved(atZip: readonly string[][], before: readonly string[]): void {
  const made = [...new Set(atZip.flat())].filter((name) => !before.includes(name));
  expect(made).toHaveLength(1);
  expect(existsSync(join(root, made[0] as string))).toBe(false);
}

test.skipIf(withoutUnzip)(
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

test.skipIf(withoutUnzip)(
  "with --cache, a run whose zip fails to extract ends with status 1 and leaves no zip",
  () => {
    const cache = directory("cache");
    const { printed, status } = runTool(
      ["--main", "2", "--cache", cache],
      standIn({
        zip: (run) =>
          run.run === 102
            ? answered("these bytes are no zip")
            : answered(storedZip("report.json", run.report)),
      }).gh
    );
    expect(status).toBe(1);
    expect(printed.at(-1)).toStartWith(`unzip -p ${join(cache, "102.zip")} report.json exited `);
    // The run read before the one that failed keeps its report; the failed one has none.
    expect(readdirSync(cache)).toEqual(["101.json"]);
  }
);

test.skipIf(withoutUnzip)(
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

test.skipIf(withoutUnzip)(
  "without --cache, the temporary directory the tool made is gone after a run that succeeds",
  () => {
    const before = toolDirectories();
    const { atZip, gh } = standIn();
    const { status } = runTool(["--main", "2"], gh);
    expect(status).toBe(0);
    expectMadeAndRemoved(atZip, before);
  }
);

test("without --cache, the temporary directory the tool made is gone after a failed gh call", () => {
  const before = toolDirectories();
  const [first] = mainRuns;
  const stderr =
    `HTTP 404: Not Found (https://api.github.com/repos/o/r/actions/artifacts/${first.artifact}` +
    "/zip)\n";
  const { atZip, gh } = standIn({
    zip: () => ({
      status: 1,
      stderr: Buffer.from(stderr),
      stdout: Buffer.alloc(0),
    }),
  });
  const { printed, status } = runTool(["--main", "2"], gh);
  expect(status).toBe(1);
  expect(printed.at(-1)).toBe(
    `gh api repos/{owner}/{repo}/actions/artifacts/${first.artifact}/zip exited 1:\n${stderr}`
  );
  expectMadeAndRemoved(atZip, before);
});

test.skipIf(withoutUnzip)(
  "without --cache, the temporary directory the tool made is gone after a zip fails to extract",
  () => {
    const before = toolDirectories();
    const { atZip, gh } = standIn({ zip: () => answered("these bytes are no zip") });
    const { status } = runTool(["--main", "2"], gh);
    expect(status).toBe(1);
    expectMadeAndRemoved(atZip, before);
  }
);

test.skipIf(withoutUnzip)(
  "the table is the one weightsOf makes from the reports read, in the listings' order, at the read time",
  () => {
    const read = new Date("2026-12-01T12:00:00.000Z");
    setSystemTime(read);
    const ran = runTool(["--main", "2"], standIn().gh);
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

test.skipIf(withoutUnzip)(
  "the listing takes both names' artifacts newest first by id, one for each of main's runs, past a pull request's and an expired one",
  () => {
    const [first, second] = mainRuns;
    const listed: readonly ServedRun[] = [
      ...mainRuns,
      // A pull request's run, newer than both, under ci.yaml's name.
      { ...first, artifact: 9010, branch: "legion/a-change", run: 201 },
      // An expired report of main's, newer than the second run's, under the nightly's name.
      { ...second, artifact: 9005, expired: true, run: 103 },
      // The first run listed again, under the nightly's name, by an older artifact.
      { ...second, artifact: 8000, commit: first.commit, run: first.run },
    ];
    const cache = directory("cache");
    const { calls, gh } = standIn({ listed });
    expect(runTool(["--main", "2", "--cache", cache], gh).status).toBe(0);
    expect(calls).toContain(`api ${listingOf(ciName)}`);
    expect(calls).toContain(`api ${listingOf(nightlyName)}`);
    expect(zipCalls(calls)).toEqual(
      mainRuns.map(({ artifact }) => `api repos/{owner}/{repo}/actions/artifacts/${artifact}/zip`)
    );
    expect(readdirSync(cache).sort()).toEqual(["101.json", "102.json"]);
    // The listings hold no third run of main's: the older artifact of the first run is no other.
    const fewer = runTool(["--main", "3", "--cache", cache], standIn({ listed }).gh);
    expect(fewer.status).toBe(1);
    expect(fewer.printed.at(-1)).toBe(
      `the ${ciName} and ${nightlyName} artifacts hold 2 of main's full-lane runs, fewer than ` +
        "the 3 asked for: ask for fewer"
    );
  }
);

test.skipIf(withoutUnzip)(
  "a run --run names is read under whichever of the two names it has",
  () => {
    const [first, second] = mainRuns;
    const named: readonly ServedRun[] = [
      {
        ...first,
        artifact: 9101,
        branch: "legion/a-lane-label",
        commit: "3333333333333333333333333333333333333333",
        run: 301,
      },
      {
        ...second,
        artifact: 9102,
        branch: "legion/a-dispatched-nightly",
        commit: "4444444444444444444444444444444444444444",
        run: 302,
      },
    ];
    const cache = directory("cache");
    const { calls, gh } = standIn({ named });
    const { status } = runTool(
      ["--main", "2", "--run", "301", "--run", "302", "--cache", cache],
      gh
    );
    expect(status).toBe(0);
    for (const run of [301, 302]) {
      for (const name of [ciName, nightlyName]) {
        expect(calls).toContain(
          `api repos/{owner}/{repo}/actions/runs/${run}/artifacts?name=${name}`
        );
      }
    }
    expect(zipCalls(calls)).toEqual(
      [...mainRuns, ...named].map(
        ({ artifact }) => `api repos/{owner}/{repo}/actions/artifacts/${artifact}/zip`
      )
    );
    expect(readdirSync(cache).sort()).toEqual(["101.json", "102.json", "301.json", "302.json"]);
  }
);

test("a run --run names that has neither name ends the tool with status 1, naming both, before any download", () => {
  const { calls, gh } = standIn();
  const { printed, status } = runTool(["--main", "2", "--run", "303"], gh);
  expect(status).toBe(1);
  expect(printed.at(-1)).toBe(
    `run 303 has no ${ciName} or ${nightlyName} artifact: name a full-lane run whose first ` +
      "attempt uploaded its merged report"
  );
  expect(zipCalls(calls)).toEqual([]);
});

test("a workflow whose upload step is missing ends the tool with status 1, naming the file and the step, before any call or directory", () => {
  const before = toolDirectories();
  const from = join(workflowSets, "missing-step");
  const { calls, gh } = standIn();
  const { printed, status } = runTool(["--main", "2"], gh, from);
  expect(status).toBe(1);
  expect(printed.at(-1)).toStartWith(
    `${join(from, "dispatch-browser.yaml")} has no step with the id merged-report in its job merge`
  );
  expect(calls).toEqual([]);
  expect(toolDirectories()).toEqual(before);
});
