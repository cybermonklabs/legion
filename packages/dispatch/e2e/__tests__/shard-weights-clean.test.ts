/** `e2e/tools/shard-weights.ts` writes the table that `weightsOf` makes at the read time,
 *  using the reports in listing order. A `gh` stand-in serves each report as a zip. */
import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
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

const withoutUnzip = skipWithout("unzip");
/** The tool's `tmpdir()`, so the directory it makes without `--cache` is made here. */
const root = temporaryTmpdir("shard-weights-clean");
const directory = temporaryDirectories("clean-run", { root });

// A row that pins the clock (`setSystemTime`) and throws before it is done would leave it pinned,
// so the real clock comes back here after every row.
afterEach(() => {
  setSystemTime();
});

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

/** Main's two runs the listing holds, newest first: each one's artifact, commit and report. */
const mainRuns = [
  {
    artifact: 9001,
    commit: "1111111111111111111111111111111111111111",
    report: reportOf({ first: 1500, second: 4000 }),
    run: 101,
  },
  {
    artifact: 9002,
    commit: "2222222222222222222222222222222222222222",
    report: reportOf({ first: 2500, second: 3000 }),
    run: 102,
  },
] as const;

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

/** The first page of the `dispatch-browser-report-1` artifacts, the one call the listing makes
 *  when the page holds fewer than a hundred. */
const listing =
  "repos/{owner}/{repo}/actions/artifacts?name=dispatch-browser-report-1&per_page=100&page=1";

/** The directories the tool made under the test's TMPDIR. */
function toolDirectories(): string[] {
  return readdirSync(root).filter((name) => name.startsWith("shard-weights-"));
}

/** A `gh` that lists `mainRuns`, serves each run's report as a zip and records each call. */
function standIn() {
  const calls: string[] = [];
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
      if (asked !== undefined) return answered(storedZip("report.json", asked.report));
    }
    throw new Error(`the stand-in has no answer for gh ${args.join(" ")}`);
  };
  return { calls, gh };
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

test.skipIf(withoutUnzip)(
  "the table is the one weightsOf makes from the reports read, in the listing's order, at the read time",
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
