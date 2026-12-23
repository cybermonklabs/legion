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
const root = temporaryTmpdir("shard-weights-clean");
const directory = temporaryDirectories("clean-run", { root });

afterEach(() => {
  setSystemTime();
});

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

function storedZip(name: string, text: string): Buffer {
  const path = Buffer.from(name);
  const data = Buffer.from(text);
  const crc = Bun.hash.crc32(data);
  const local = Buffer.alloc(30);
  local.writeUInt32LE(0x04034b50, 0);
  local.writeUInt16LE(20, 4);
  local.writeUInt16LE(0x21, 12);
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

function answered(stdout: string | Buffer): GhResult {
  return { status: 0, stderr: Buffer.alloc(0), stdout: Buffer.from(stdout) };
}

const listing =
  "repos/{owner}/{repo}/actions/artifacts?name=dispatch-browser-report-1&per_page=100&page=1";

function toolDirectories(): string[] {
  return readdirSync(root).filter((name) => name.startsWith("shard-weights-"));
}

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
