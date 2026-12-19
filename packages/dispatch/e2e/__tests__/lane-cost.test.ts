/** What a browser run costs, read by e2e/tools/lane-cost.ts (`laneCost`) over the fixture run in
 *  fixtures/lane-cost/: three targets of a population, the merged report Playwright 1.64.1's
 *  `merge-reports --reporter=json` wrote from their blob reports, and their records as the test
 *  legs upload them (`<leg>/ordinary/bep.json` and `testlogs/packages/dispatch/<target>/`).
 *
 *  The run: `e2e_full_shard_1` (real stack) ran `e2e/a.e2e.ts` in chromium twice (4.0 s and 3.0 s,
 *  each seeding two issues and a comment before opening an issue page) and in iphone once (0.3 s),
 *  `e2e/b.e2e.ts` in webkit once with a retry (2.0 s failed, 1.5 s passed), and skipped one webkit
 *  row of 0.7 s; `e2e_full_shard_2` (stubbed) ran two rows of `e2e/c.stub.e2e.ts` of 2.0 s each;
 *  `e2e_chromium_alone` (real stack) ran one row of 6.0 s and, as the alone targets of run
 *  50040966273 did, left no server log. 20.8 row-seconds over 7 rows that ran.
 *
 *  The fixture keeps each blob report as `blob-report/<name>.jsonl`, text a reviewer can read, and
 *  each leg's Build Event Protocol file as `bep.jsonl`, since the e2e program reads every `.json`
 *  fixture as JSON and a BEP file is one JSON object a line; `layRecords()` lays the records out in
 *  a temporary directory as a leg uploads them, each blob report zipped as the blob reporter zips it. */
import { beforeAll, expect, test } from "bun:test";
import {
  cpSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { deflateRawSync } from "node:zlib";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

import { laneCost } from "../tools/lane-cost";

const fixtures = join(import.meta.dir, "fixtures", "lane-cost");
const population = join(fixtures, "population.json");
const report = join(fixtures, "report.json");
const directory = temporaryDirectories("lane-cost");
/** The records as the fixture gives them, which the rows that change nothing read. */
const shared = temporaryDirectory("lane-cost-records");

const shard1 = "//packages/dispatch:e2e_full_shard_1";
const shard2 = "//packages/dispatch:e2e_full_shard_2";
const alone = "//packages/dispatch:e2e_chromium_alone";

/** A zip of one entry, `name` holding `text`, deflated (method 8) as the blob reporter writes it
 *  or stored (method 0): its local header, the data, the central directory's one entry and the end
 *  record (PKWARE's APPNOTE.TXT, 4.3). */
function zipOf(name: string, text: string, method: 0 | 8): Buffer {
  const path = Buffer.from(name);
  const data = Buffer.from(text);
  const packed = method === 8 ? deflateRawSync(data) : data;
  const crc = Bun.hash.crc32(data);
  const local = Buffer.alloc(30);
  local.writeUInt32LE(0x04034b50, 0);
  local.writeUInt16LE(20, 4);
  local.writeUInt16LE(method, 8);
  local.writeUInt16LE(0x21, 12); // modified 1980-01-01, the format's first day
  local.writeUInt32LE(crc, 14);
  local.writeUInt32LE(packed.length, 18);
  local.writeUInt32LE(data.length, 22);
  local.writeUInt16LE(path.length, 26);
  const central = Buffer.alloc(46);
  central.writeUInt32LE(0x02014b50, 0);
  central.writeUInt16LE(20, 4);
  central.writeUInt16LE(20, 6);
  central.writeUInt16LE(method, 10);
  central.writeUInt16LE(0x21, 14);
  central.writeUInt32LE(crc, 16);
  central.writeUInt32LE(packed.length, 20);
  central.writeUInt32LE(data.length, 24);
  central.writeUInt16LE(path.length, 28);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length + path.length, 12);
  end.writeUInt32LE(local.length + path.length + packed.length, 16);
  return Buffer.concat([local, path, packed, central, path, end]);
}

/** Every file under `dir`, as paths. */
function filesUnder(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    return statSync(path).isDirectory() ? filesUnder(path) : [path];
  });
}

/** Lays the fixture's records out in `dir` as a leg uploads them: each blob report zipped as
 *  `report.jsonl` (shard 2's stored, the others deflated) and each `bep.jsonl` named `bep.json`. */
function layRecords(dir: string): void {
  cpSync(join(fixtures, "records"), dir, { recursive: true });
  for (const path of filesUnder(dir).filter((file) => file.endsWith(".jsonl"))) {
    const text = readFileSync(path, "utf8");
    if (path.endsWith("bep.jsonl")) {
      writeFileSync(path.replace(/\.jsonl$/u, ".json"), text);
    } else {
      const method = path.includes("e2e_full_shard_2") ? 0 : 8;
      writeFileSync(path.replace(/\.jsonl$/u, ".zip"), zipOf("report.jsonl", text, method));
    }
    rmSync(path);
  }
}

// Laying the records out zips each blob report; on a loaded machine that outlasts the hook's
// default of five seconds, which would fail a run whose rows all passed.
beforeAll(() => layRecords(shared), 60_000);

/** A fresh copy of the records, after `edit` changed it. */
function records(edit: (dir: string) => void): string {
  const dir = directory("records");
  layRecords(dir);
  edit(dir);
  return dir;
}

/** The record directory of `target` (a name, `e2e_full_shard_1`) under a laid-out copy. */
function recordOf(dir: string, leg: number, target: string): string {
  return join(
    dir,
    `bazel-bep-test-browser-${leg}`,
    "ordinary",
    "testlogs",
    "packages",
    "dispatch",
    target
  );
}

/** A copy of the population fixture with its targets changed by `edit`. */
function populationWith(
  edit: (targets: Record<string, unknown>[]) => Record<string, unknown>[]
): string {
  const path = join(directory("population"), "population.json");
  const index = JSON.parse(readFileSync(population, "utf8"));
  writeFileSync(path, JSON.stringify({ ...index, targets: edit(index.targets) }));
  return path;
}

/** A copy of the report fixture with every result changed by `edit`, or with no file at all. */
function reportWith(edit: (report: { suites: unknown[] }) => unknown): string {
  const path = join(directory("report"), "report.json");
  writeFileSync(path, JSON.stringify(edit(JSON.parse(readFileSync(report, "utf8")))));
  return path;
}

/** The status `laneCost` returns for `args`, and the lines it printed to stdout and stderr. */
function run(args: readonly string[]): { status: number; out: string[]; err: string[] } {
  const out: string[] = [];
  const err: string[] = [];
  const status = laneCost(args, { out: (line) => out.push(line), err: (line) => err.push(line) });
  return { err, out, status };
}

const byTarget = [
  `target ${shard1} (real): 10.8 row-seconds, 51.9%, 4 rows`,
  `target ${alone} (real): 6.0 row-seconds, 28.8%, 1 row`,
  `target ${shard2} (stub): 4.0 row-seconds, 19.2%, 2 rows`,
];

test("row-seconds by target, spec, project and stack count every attempt that ran and no skipped one", () => {
  const { err, out, status } = run(["--population", population, "--report", report]);
  expect(err).toEqual([]);
  expect(status).toBe(0);
  expect(out).toEqual([
    "row-seconds 20.8 over 7 rows that ran",
    "stack real: 16.8 row-seconds, 80.8%, 5 rows",
    "stack stub: 4.0 row-seconds, 19.2%, 2 rows",
    "project chromium: 7.0 row-seconds, 33.7%, 2 rows",
    "project chromium-alone: 6.0 row-seconds, 28.8%, 1 row",
    "project stub: 4.0 row-seconds, 19.2%, 2 rows",
    "project webkit: 3.5 row-seconds, 16.8%, 1 row",
    "project iphone: 0.3 row-seconds, 1.4%, 1 row",
    ...byTarget,
    "spec e2e/a.e2e.ts: 7.3 row-seconds, 35.1%, 3 rows, projects chromium iphone",
    "spec e2e/d.e2e.ts: 6.0 row-seconds, 28.8%, 1 row, projects chromium-alone",
    "spec e2e/c.stub.e2e.ts: 4.0 row-seconds, 19.2%, 2 rows, projects stub",
    "spec e2e/b.e2e.ts: 3.5 row-seconds, 16.8%, 1 row, projects webkit",
  ]);
});

test("--json gives the same figures as the lines", () => {
  const { out, status } = run(["--population", population, "--report", report, "--json"]);
  expect(status).toBe(0);
  const figures = JSON.parse(out.join("\n"));
  expect(figures.rowSeconds).toBeCloseTo(20.8, 6);
  expect(figures.rows).toBe(7);
  expect(
    figures.byStack.map((s: { name: string; seconds: number }) => [s.name, s.seconds])
  ).toEqual([
    ["real", 16.8],
    ["stub", 4],
  ]);
  expect(figures.byTarget[0]).toMatchObject({
    name: shard1,
    stack: "real",
    seconds: 10.8,
    rows: 4,
  });
  expect(figures.bySpec[0]).toMatchObject({
    name: "e2e/a.e2e.ts",
    seconds: 7.3,
    rows: 3,
    projects: ["chromium", "iphone"],
  });
  expect(figures.byProject.at(-1)).toMatchObject({ name: "iphone", seconds: 0.3, rows: 1 });
  expect(figures.byRow.length).toBe(7);
  expect(figures.byRow[0]).toEqual({
    name: "e2e/d.e2e.ts › waits out the clock › chromium-alone › ",
    seconds: 6,
    stack: "real",
    target: alone,
  });
  expect(figures.byRow).toContainEqual({
    name: "e2e/b.e2e.ts › the board › keeps its order › webkit › ",
    seconds: 3.5,
    stack: "real",
    target: shard1,
  });
});

test("the records' own blob reports give the same rows when no report is named, and each target's timing", () => {
  const { err, out, status } = run(["--population", population, "--records", shared]);
  expect(err).toEqual([]);
  expect(status).toBe(0);
  expect(out).toContain("row-seconds 20.8 over 7 rows that ran");
  expect(out).toEqual(expect.arrayContaining(byTarget));
  expect(out).toEqual(
    expect.arrayContaining([
      `timing ${shard1} (real): ran 21.8 s, first row 10000 ms after the target started, 14.0 s outside rows`,
      `timing ${alone} (real): ran 10.0 s, first row 3000 ms after the target started, 4.0 s outside rows`,
      `timing ${shard2} (stub): ran 6.0 s, first row 1500 ms after the target started, 4.0 s outside rows`,
      "time outside rows: 22.0 s, 105.8% of row-seconds",
    ])
  );
});

test("with a report and records, each report row is placed in the target whose blob report holds it", () => {
  const { err, out, status } = run([
    "--population",
    population,
    "--report",
    report,
    "--records",
    shared,
  ]);
  expect(err).toEqual([]);
  expect(status).toBe(0);
  expect(out).toEqual(expect.arrayContaining(byTarget));
});

test("--records exits 2 and names each population target that left no record", () => {
  const extra = populationWith((targets) => [
    ...targets,
    {
      label: "//packages/dispatch:e2e_full_shard_3",
      tags: ["e2e-lane:full", "e2e-shard:3"],
      stack: "real",
      projects: ["chromium"],
      specs: ["e2e/z.e2e.ts"],
    },
  ]);
  const missing = run(["--population", extra, "--report", report, "--records", shared]);
  expect(missing.status).toBe(2);
  expect(missing.err).toContain(
    `//packages/dispatch:e2e_full_shard_3 left no record under ${shared}`
  );
  expect(missing.err).toContain(
    "the population names //packages/dispatch:e2e_full_shard_3, which has no result in the rows read"
  );

  // A record taken away is named the same way, and the report's rows it held are named as rows no
  // record holds rather than counted in another target.
  const without = records((copy) =>
    rmSync(recordOf(copy, 2, "e2e_full_shard_2"), { recursive: true })
  );
  const gone = run(["--population", population, "--report", report, "--records", without]);
  expect(gone.status).toBe(2);
  expect(gone.err).toContain(`${shard2} left no record under ${without}`);
  expect(gone.err).toContain(
    '2 rows of the report match no attempt of a blob report in the records: "e2e/c.stub.e2e.ts › draws an issue › stub › ", "e2e/c.stub.e2e.ts › draws the list › stub › "'
  );
  expect(gone.out).toContain("target UNKNOWN (UNKNOWN): 4.0 row-seconds, 19.2%, 2 rows");
});

test("a report whose every row was skipped, and an empty report, print UNKNOWN and exit 2", () => {
  const skipped = reportWith((whole) =>
    JSON.parse(
      JSON.stringify(whole).replaceAll(/"status":"(passed|failed)"/gu, '"status":"skipped"')
    )
  );
  const allSkipped = run(["--population", population, "--report", skipped, "--budget", "100"]);
  expect(allSkipped.status).toBe(2);
  expect(allSkipped.out).toEqual(["row-seconds UNKNOWN over 0 rows that ran"]);
  expect(allSkipped.err).toContain(`UNKNOWN: no row of ${skipped} ran, so it shows no row-seconds`);
  expect(allSkipped.err).toContain("budget --budget 100: UNKNOWN, no row-seconds were read");

  const empty = reportWith((whole) => ({ ...whole, suites: [] }));
  const none = run(["--population", population, "--report", empty]);
  expect(none.status).toBe(2);
  expect(none.out).toEqual(["row-seconds UNKNOWN over 0 rows that ran"]);
  expect(none.err).toContain(`UNKNOWN: no row of ${empty} ran, so it shows no row-seconds`);

  const json = run(["--population", population, "--report", empty, "--json"]);
  expect(json.status).toBe(2);
  expect(JSON.parse(json.out.join("\n")).rowSeconds).toBeNull();
});

/** Gives the alone target of a laid-out copy the server log the fixture leaves out: one call of
 *  the row's own process before its first page, so every row's seed calls are known and a seed
 *  budget the run meets can show as met. */
function withAloneLog(copy: string): void {
  const worker = join(
    recordOf(copy, 2, "e2e_chromium_alone"),
    "test.outputs",
    "dispatch-e2e-record",
    "workers",
    "worker-0"
  );
  mkdirSync(worker, { recursive: true });
  writeFileSync(
    join(worker, "dispatch.log"),
    'time=2026-12-17T09:34:13.200Z level=INFO msg="dispatch: request" method=POST route=/api/v1/agents path=/api/v1/agents caller_kind=shared-token caller="" host=127.0.0.1:5000 address=127.0.0.1 peer=127.0.0.1 user_agent=node status=201 elapsed_ms=12 bytes=10 db_ms=9 db_calls=3 db_wait_ms=0 roster_wait_ms=0\n'
  );
}

test("each budget exits 1 when the run passes it, naming it, and 0 when the run meets it", () => {
  const dir = records(withAloneLog);
  const base = [
    "--population",
    population,
    "--report",
    report,
    "--records",
    dir,
    "--requests",
    dir,
  ];
  const cases: [string[], number, string][] = [
    [["--budget", "20"], 1, "budget --budget 20: passed, 20.8 row-seconds is over 20"],
    [["--budget", "21"], 0, "budget --budget 21: met, 20.8 row-seconds"],
    [
      ["--real-budget", "7"],
      1,
      "budget --real-budget 7: passed, the chromium and iphone rows of real-stack targets take 7.3 row-seconds, over 7",
    ],
    [
      ["--real-budget", "8"],
      0,
      "budget --real-budget 8: met, the chromium and iphone rows of real-stack targets take 7.3 row-seconds",
    ],
    [["--target-max", "21"], 1, `budget --target-max 21: passed by ${shard1}, which ran 21.8 s`],
    [["--target-max", "22"], 0, "budget --target-max 22: met, the longest target ran 21.8 s"],
    [
      ["--start-budget", "real=9999,stub=2000"],
      1,
      `budget --start-budget real=9999: passed by ${shard1}, whose first row started 10000 ms after the target`,
    ],
    [
      ["--start-budget", "real=10000,stub=1499"],
      1,
      `budget --start-budget stub=1499: passed by ${shard2}, whose first row started 1500 ms after the target`,
    ],
    [
      ["--start-budget", "real=10000,stub=1500"],
      0,
      "budget --start-budget real=10000,stub=1500: met, the latest first rows started 10000 ms (real) and 1500 ms (stub) after their targets",
    ],
    [
      ["--overhead", "1.05"],
      1,
      "budget --overhead 1.05: passed, time outside rows is 105.8% of row-seconds",
    ],
    [
      ["--overhead", "1.06"],
      0,
      "budget --overhead 1.06: met, time outside rows is 105.8% of row-seconds",
    ],
    [
      ["--seed-share", "0.18"],
      1,
      "budget --seed-share 0.18: passed, the seed phase is 18.3% of row-seconds",
    ],
    [
      ["--seed-share", "0.19"],
      0,
      "budget --seed-share 0.19: met, the seed phase is 18.3% of row-seconds",
    ],
    [
      ["--seed-requests", "2"],
      1,
      'budget --seed-requests 2: passed by 2 rows; the most, 3, by "e2e/a.e2e.ts › opens the issue › chromium › " (retry 0)',
    ],
    [
      ["--seed-requests", "3"],
      0,
      "budget --seed-requests 3: met, no row sends more than 3 requests before its first page",
    ],
    [
      ["--no-duplicate-seeds"],
      1,
      "budget --no-duplicate-seeds: passed, 2 rows are in 1 duplicate seed group",
    ],
  ];
  for (const [flags, status, line] of cases) {
    const result = run([...base, ...flags]);
    expect({ flags, status: result.status }).toEqual({ flags, status });
    expect(status === 1 ? result.err : result.out).toContain(line);
  }

  // The duplicate seed: the second chromium row of a.e2e.ts no longer makes its comment.
  const distinct = records((copy) => {
    withAloneLog(copy);
    const log = join(
      recordOf(copy, 1, "e2e_full_shard_1"),
      "test.outputs",
      "dispatch-e2e-record",
      "workers",
      "worker-1",
      "dispatch.log"
    );
    writeFileSync(
      log,
      readFileSync(log, "utf8")
        .split("\n")
        .filter((line) => !line.includes("/comments"))
        .join("\n")
    );
  });
  const met = run([
    "--population",
    population,
    "--report",
    report,
    "--requests",
    distinct,
    "--no-duplicate-seeds",
  ]);
  expect(met.status).toBe(0);
  expect(met.out).toContain(
    "budget --no-duplicate-seeds: met, no two rows of one spec and project send the same seed calls and open the same first page"
  );
});

/** Writes the blob report `file` (its name in the fixture, `report-full-shard-1.jsonl`) of
 *  `target` in a laid-out copy again, its fixture text changed by `edit`. */
function blobWith(
  copy: string,
  leg: number,
  target: string,
  file: string,
  edit: (text: string) => string
): void {
  const text = readFileSync(
    join(
      fixtures,
      "records",
      `bazel-bep-test-browser-${leg}`,
      "ordinary",
      "testlogs",
      "packages",
      "dispatch",
      target,
      "test.outputs",
      "blob-report",
      file
    ),
    "utf8"
  );
  writeFileSync(
    join(
      recordOf(copy, leg, target),
      "test.outputs",
      "blob-report",
      file.replace(/\.jsonl$/u, ".zip")
    ),
    zipOf("report.jsonl", edit(text), 8)
  );
}

/** Rewrites each `testResult` event of every BEP file of a laid-out copy with `edit`. */
function bepWith(
  copy: string,
  edit: (lines: Record<string, unknown>[]) => Record<string, unknown>[]
): void {
  for (const path of filesUnder(copy).filter((file) => file.endsWith("bep.json"))) {
    const events = readFileSync(path, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as Record<string, unknown>);
    writeFileSync(
      path,
      `${edit(events)
        .map((event) => JSON.stringify(event))
        .join("\n")}\n`
    );
  }
}

// A describe with no title (conversation-large.e2e.ts holds one) adds nothing to a row's
// identity, in a blob report as in a merged one, so the two place the same rows.
test("a blob report's describe with no title adds nothing to a row's identity", () => {
  const untitled = records((copy) =>
    blobWith(copy, 2, "e2e_full_shard_2", "report-full-shard-2.jsonl", (text) => {
      const lines = text.split("\n");
      const at = lines.findIndex((line) => line.includes('"method":"onProject"'));
      lines[at] = (lines[at] ?? "")
        .replace(
          '"entries":[',
          '"entries":[{"title":"","location":{"file":"c.stub.e2e.ts","line":2,"column":1},"entries":['
        )
        .replace(/\]\}\]\}\}\}$/u, "]}]}]}}}");
      return lines.join("\n");
    })
  );
  const { out, status } = run(["--population", population, "--records", untitled, "--json"]);
  const names = (JSON.parse(out.join("\n")).byRow as { name: string }[]).map((row) => row.name);
  expect(names).toContain("e2e/c.stub.e2e.ts › draws the list › stub › ");
  expect(names.filter((name) => name.includes("›  ›"))).toEqual([]);
  expect(status).toBe(0);
});

// The seed checks read every row that ran: the two chromium rows of a.e2e.ts send three seed calls
// each, and here they end after 400 and 300 ms, so a reader that skips rows under 500 ms, as
// setup.py did, would pass them.
test("the seed budgets read every row that ran, however short", () => {
  const fast = records((copy) =>
    blobWith(copy, 1, "e2e_full_shard_1", "report-full-shard-1.jsonl", (text) =>
      text
        .replace('"duration":4000,"status"', '"duration":400,"status"')
        .replace('"duration":3000,"status"', '"duration":300,"status"')
    )
  );
  const { err, status } = run([
    "--population",
    population,
    "--requests",
    fast,
    "--seed-requests",
    "2",
  ]);
  expect(err).toContain(
    'budget --seed-requests 2: passed by 2 rows; the most, 3, by "e2e/a.e2e.ts › opens the issue › chromium › " (retry 0)'
  );
  expect(status).toBe(1);
});

// CI retries a failed row once (playwright.config.ts's retries under CI): a retry that seeds what
// its first attempt seeded is the same row, which no seed budget may count as its own duplicate.
test("a retried row whose attempts share their seed calls and first page is one row, in no duplicate seed group", () => {
  const retried = records((copy) => {
    withAloneLog(copy);
    const workers = join(
      recordOf(copy, 1, "e2e_full_shard_1"),
      "test.outputs",
      "dispatch-e2e-record",
      "workers"
    );
    // The second chromium row of a.e2e.ts no longer makes its comment, so it shares no seed.
    const second = join(workers, "worker-1", "dispatch.log");
    writeFileSync(
      second,
      readFileSync(second, "utf8")
        .split("\n")
        .filter((line) => !line.includes("/comments"))
        .join("\n")
    );
    // The webkit row's retry seeds the project its first attempt seeded, then opens the same page.
    const first = join(workers, "worker-0", "dispatch.log");
    writeFileSync(
      first,
      `${readFileSync(first, "utf8").trimEnd()}\ntime=2026-12-17T09:33:37.600Z level=INFO msg="dispatch: request" method=POST route=/api/v1/projects path=/api/v1/projects caller_kind=shared-token caller="" host=127.0.0.1:5000 address=127.0.0.1 peer=127.0.0.1 user_agent=node status=201 elapsed_ms=30 bytes=10 db_ms=25 db_calls=3 db_wait_ms=0 roster_wait_ms=0\n`
    );
  });
  const { out, status } = run([
    "--population",
    population,
    "--report",
    report,
    "--requests",
    retried,
    "--no-duplicate-seeds",
  ]);
  expect(out).toEqual(
    expect.arrayContaining([
      `row "e2e/b.e2e.ts › the board › keeps its order › webkit › " (retry 0, ${shard1}): seed phase 300 ms, 1 seed request; served 1 request in 30 ms (25 ms in the database), 1 of them in 30 ms from the test's own process`,
      `row "e2e/b.e2e.ts › the board › keeps its order › webkit › " (retry 1, ${shard1}): seed phase 0 ms, 1 seed request; served 2 requests in 45 ms (35 ms in the database), 1 of them in 30 ms from the test's own process`,
      "duplicate seed groups: 0 of 7 rows whose seed calls are known",
      "budget --no-duplicate-seeds: met, no two rows of one spec and project send the same seed calls and open the same first page",
    ])
  );
  expect(status).toBe(0);
});

// A group whose server never started writes test.xml and no blob report: with the report missing
// its rows too, the tool would count that target as 0 and meet every budget.
test("a record with no blob report makes the figures UNKNOWN, with a report or without", () => {
  const noBlob = records((copy) =>
    rmSync(join(recordOf(copy, 2, "e2e_full_shard_2"), "test.outputs", "blob-report"), {
      recursive: true,
    })
  );
  const partial = reportWith((whole) => ({
    ...whole,
    suites: whole.suites.filter((suite) => (suite as { title: string }).title !== "c.stub.e2e.ts"),
  }));
  for (const extra of [["--report", partial], []]) {
    const { err, out, status } = run([
      "--population",
      population,
      "--records",
      noBlob,
      ...extra,
      "--budget",
      "18",
    ]);
    expect(err.join("\n")).toContain(
      `UNKNOWN: ${shard2} left no blob report in ${join(recordOf(noBlob, 2, "e2e_full_shard_2"), "test.outputs", "blob-report")}, so its rows are not known`
    );
    expect(err).toContain(
      `budget --budget 18: UNKNOWN, 16.8 row-seconds were read, and the rows of ${shard2}, which left no blob report, are not known`
    );
    expect(out.join("\n")).not.toContain("budget --budget 18: met");
    expect({ extra, status }).toEqual({ extra, status: 2 });
  }
  // The rows with seed calls are in the two records that lost their blob reports: no seed budget
  // may say met over the stubbed rows that are left.
  const noSeedBlobs = records((copy) => {
    for (const target of [
      [1, "e2e_full_shard_1"],
      [2, "e2e_chromium_alone"],
    ] as const) {
      rmSync(join(recordOf(copy, target[0], target[1]), "test.outputs", "blob-report"), {
        recursive: true,
      });
    }
  });
  const seeds = run([
    "--population",
    population,
    "--requests",
    noSeedBlobs,
    "--seed-requests",
    "2",
    "--no-duplicate-seeds",
  ]);
  expect(seeds.err).toEqual(
    expect.arrayContaining([
      `budget --seed-requests 2: UNKNOWN, no row read is over it, but ${alone}, ${shard1} left no blob report, so the seed calls of its rows are not known`,
      `budget --no-duplicate-seeds: UNKNOWN, no two rows read share a seed, but ${alone}, ${shard1} left no blob report, so the seed calls of its rows are not known`,
    ])
  );
  expect(seeds.status).toBe(2);
});

// A merged report built from fewer blob reports than the run left (a leg whose artifact did not
// upload) gives row-seconds that are too low, so a budget over it cannot be met.
test("a report that lacks rows the records' blob reports hold exits 2 and meets no budget", () => {
  const partial = reportWith((whole) => ({
    ...whole,
    suites: whole.suites.filter((suite) => (suite as { title: string }).title !== "c.stub.e2e.ts"),
  }));
  const { err, out, status } = run([
    "--population",
    population,
    "--report",
    partial,
    "--records",
    shared,
    "--budget",
    "100000",
  ]);
  expect(out).toContain("row-seconds 16.8 over 5 rows that ran");
  expect(err).toContain(
    'UNKNOWN: 2 rows of the records\' blob reports are in no row of the report, so the report holds less than the run ran: "e2e/c.stub.e2e.ts › draws an issue › stub › ", "e2e/c.stub.e2e.ts › draws the list › stub › "'
  );
  expect(err).toContain(
    "budget --budget 100000: UNKNOWN, 16.8 row-seconds were read, and the report lacks 2 rows the records' blob reports hold"
  );
  expect(status).toBe(2);
});

// Bazel 8.9.0 gives a disk cache hit this run's start and the stored run's duration, and its blob
// reports are the stored run's: such a target's timing is no timing of this run's.
test("a target whose result a cache served has no timing, so a timing budget is UNKNOWN", () => {
  const day = 86_400_000;
  const cached = records((copy) =>
    bepWith(copy, (events) =>
      events.map((event) => {
        const result = event.testResult as Record<string, unknown> | undefined;
        if (result === undefined) return event;
        const start = Number(result.testAttemptStartMillisEpoch) + day;
        return {
          ...event,
          testResult: {
            ...result,
            executionInfo: { cachedRemotely: true, strategy: "disk cache hit" },
            testAttemptStart: new Date(start).toISOString(),
            testAttemptStartMillisEpoch: String(start),
          },
        };
      })
    )
  );
  const { err, out, status } = run([
    "--population",
    population,
    "--records",
    cached,
    "--start-budget",
    "real=500,stub=500",
  ]);
  expect(out).toContain(
    `timing ${shard1} (real): ran UNKNOWN, first row UNKNOWN after the target started, UNKNOWN outside rows`
  );
  expect(err).toEqual(
    expect.arrayContaining([
      `UNKNOWN: ${shard1}'s test result in ${join(cached, "bazel-bep-test-browser-1", "ordinary", "bep.json")} came from a cache, so its run time and its first row's start are a stored run's, not this run's`,
      `budget --start-budget real=500,stub=500: UNKNOWN, no target read started its first row late, but the stack or the start of ${alone}, ${shard1}, ${shard2} is not known`,
    ])
  );
  expect(status).toBe(2);
});

// Bazel's own attempts of a target (--flaky_test_attempts): a fast passing retry does not hide a
// first attempt that ran past the limit.
test("--target-max judges every Bazel attempt of a target, not only the last", () => {
  const retried = records((copy) =>
    bepWith(copy, (events) =>
      events.flatMap((event) => {
        const id = (event.id as { testResult?: Record<string, unknown> }).testResult;
        const result = event.testResult as Record<string, unknown> | undefined;
        if (id?.label !== shard1 || result === undefined) return [event];
        const start = Number(result.testAttemptStartMillisEpoch) - 410_000;
        const slow = {
          id: { testResult: { ...id, attempt: 1 } },
          testResult: {
            ...result,
            status: "FAILED",
            testAttemptDuration: "400s",
            testAttemptDurationMillis: "400000",
            testAttemptStart: new Date(start).toISOString(),
            testAttemptStartMillisEpoch: String(start),
          },
        };
        return [slow, { ...event, id: { testResult: { ...id, attempt: 2 } } }];
      })
    )
  );
  const { err, out, status } = run([
    "--population",
    population,
    "--records",
    retried,
    "--target-max",
    "300",
  ]);
  expect(out).toContain(
    `timing ${shard1} (real): ran 21.8 s, first row 10000 ms after the target started, 14.0 s outside rows`
  );
  expect(err).toContain(
    `budget --target-max 300: passed by ${shard1}, whose attempt 1 of 2 ran 400.0 s`
  );
  expect(status).toBe(1);
});

// A describe block whose rows share one seeded state (`blockStates`, e2e/reset.ts), written over
// shard 1's blob report and server logs: three chromium rows of `e2e/a.e2e.ts › the review corpus`
// on worker 0. The first row seeds the block inside its `blockState seed` step (two issues and a
// comment, then the hold and release of the copy), and every row then takes its copy inside a
// `blockState restore` step, whose quiesce, hold and release are the harness's own hooks. Each row
// opens the same issue page.

/** The start of the block's first row, an epoch time in ms, which every offset below counts from. */
const blockStart = 1797500100000;
/** The block's name and parameter hash, as `blockState seed <name> <hash>` gives them. */
const corpus = "review corpus 0123456789abcdef";

/** A step of a fixture row: its title, its start and length in ms from the row's start, and, for a
 *  step a hook runs, that it is inside the row's Before Hooks. */
interface FixtureStep {
  readonly title: string;
  readonly at: number;
  readonly ms: number;
  readonly subtitle?: string;
  readonly inHooks?: boolean;
}

/** A fixture row of the block: its start (from `blockStart`) and length in ms, its worker, its
 *  Before Hooks' length, its other steps, and the requests its own process sends, each at its
 *  offset from the row's start. */
interface FixtureRow {
  readonly title: string;
  readonly start: number;
  readonly ms: number;
  readonly worker: number;
  readonly hooksMs: number;
  readonly steps: readonly FixtureStep[];
  readonly requests: readonly (readonly [at: number, method: string, route: string])[];
}

const seedCalls: FixtureRow["requests"] = [
  [100, "POST", "/api/v1/artifacts/_test/quiesce"],
  [200, "POST", "/api/v1/issues"],
  [300, "POST", "/api/v1/issues"],
  [400, "POST", "/api/v1/issues/{key}/comments"],
  [600, "POST", "/api/v1/artifacts/_test/quiesce"],
];
const restoreCalls: FixtureRow["requests"] = [
  [50, "POST", "/api/v1/artifacts/_test/quiesce"],
  [250, "POST", "/api/v1/database/_test/forget"],
];
/** `calls`, moved to start `at` ms into the row. */
const shifted = (calls: FixtureRow["requests"], at: number): FixtureRow["requests"] =>
  calls.map(([offset, method, route]) => [at + offset, method, route] as const);

/** A row of the block as `blockStates` runs it: a seed step first when `seeds`, then the copy,
 *  then the issue page. */
function blockRow(title: string, start: number, seeds: boolean, worker = 0): FixtureRow {
  const restoreAt = seeds ? 1100 : 200;
  const navAt = restoreAt + 400;
  return {
    hooksMs: 100,
    ms: navAt + 1000,
    requests: [...(seeds ? shifted(seedCalls, 200) : []), ...shifted(restoreCalls, restoreAt)],
    start,
    steps: [
      ...(seeds ? [{ at: 200, ms: 900, title: `blockState seed ${corpus}` }] : []),
      { at: restoreAt, ms: 300, title: `blockState restore ${corpus}` },
      { at: navAt, ms: 300, subtitle: "/issues/CORE-1", title: "Navigate" },
    ],
    title,
    worker,
  };
}

/** The block's three rows, the first seeding it. */
const blockRows: readonly FixtureRow[] = [
  blockRow("reads the corpus", 0, true),
  blockRow("keeps the corpus", 3000, false),
  blockRow("reads the corpus again", 6000, false),
];

/** `rows` as the blob reporter writes them: chromium rows of one describe block of `e2e/a.e2e.ts`. */
function blockBlob(rows: readonly FixtureRow[]): string {
  const events: unknown[] = [
    { method: "onBlobReportMetadata", params: { pathSeparator: "/", version: 2 } },
    { method: "onConfigure", params: { config: { rootDir: "/w/legion/packages/dispatch/e2e" } } },
    {
      method: "onProject",
      params: {
        project: {
          name: "chromium",
          suites: [
            {
              entries: [
                {
                  entries: rows.map((row, index) => ({
                    location: { file: "a.e2e.ts", line: 10 + index },
                    testId: `block-test-${index}`,
                    title: row.title,
                  })),
                  location: { file: "a.e2e.ts", line: 5 },
                  title: "the review corpus",
                },
              ],
              location: { file: "a.e2e.ts" },
              title: "a.e2e.ts",
            },
          ],
        },
      },
    },
    { method: "onBegin" },
  ];
  rows.forEach((row, index) => {
    const testId = `block-test-${index}`;
    const resultId = `block-result-${index}`;
    const startTime = blockStart + row.start;
    events.push({
      method: "onTestBegin",
      params: {
        result: {
          id: resultId,
          parallelIndex: row.worker,
          retry: 0,
          startTime,
          workerIndex: row.worker,
        },
        testId,
      },
    });
    const steps = [{ at: 0, ms: row.hooksMs, title: "Before Hooks" }, ...row.steps];
    steps.forEach((step: FixtureStep, n) => {
      const id = `${resultId}-step-${n}`;
      const parent = step.inHooks ? { parentStepId: `${resultId}-step-0` } : {};
      events.push(
        {
          method: "onStepBegin",
          params: {
            resultId,
            step: {
              id,
              startTime: startTime + step.at,
              subtitle: step.subtitle,
              title: step.title,
              ...parent,
            },
            testId,
          },
        },
        { method: "onStepEnd", params: { resultId, step: { duration: step.ms, id }, testId } }
      );
    });
    events.push({
      method: "onTestEnd",
      params: { result: { duration: row.ms, id: resultId, status: "passed" }, test: { testId } },
    });
  });
  events.push({ method: "onEnd", params: { result: { status: "passed" } } });
  return events.map((event) => JSON.stringify(event)).join("\n");
}

/** A request line of a worker's server log, at `at` ms from `blockStart`. */
function requestLine(at: number, method: string, route: string): string {
  return `time=${new Date(blockStart + at).toISOString()} level=INFO msg="dispatch: request" method=${method} route=${route} path=${route} caller_kind=shared-token caller="" host=127.0.0.1:5000 address=127.0.0.1 peer=127.0.0.1 user_agent=node status=200 elapsed_ms=10 bytes=10 db_ms=5 db_calls=3 db_wait_ms=0 roster_wait_ms=0`;
}

/** A laid-out copy of the records whose shard 1 ran `rows` alone: its blob report and its
 *  workers' server logs replaced. */
function blockRecords(rows: readonly FixtureRow[]): string {
  return records((copy) => {
    withAloneLog(copy);
    const outputs = join(recordOf(copy, 1, "e2e_full_shard_1"), "test.outputs");
    writeFileSync(
      join(outputs, "blob-report", "report-full-shard-1.zip"),
      zipOf("report.jsonl", blockBlob(rows), 8)
    );
    const workers = join(outputs, "dispatch-e2e-record", "workers");
    rmSync(workers, { force: true, recursive: true });
    for (const worker of new Set(rows.map((row) => row.worker))) {
      mkdirSync(join(workers, `worker-${worker}`), { recursive: true });
      const lines = rows
        .filter((row) => row.worker === worker)
        .flatMap((row) =>
          row.requests.map(([at, method, route]) => requestLine(row.start + at, method, route))
        );
      writeFileSync(join(workers, `worker-${worker}`, "dispatch.log"), `${lines.join("\n")}\n`);
    }
  });
}

/** lane-cost over `dir`'s records with both seed budgets of B0's Verify line. */
function seedBudgets(dir: string): { status: number; out: string[]; err: string[] } {
  return run([
    "--population",
    population,
    "--records",
    dir,
    "--requests",
    dir,
    "--seed-requests",
    "2",
    "--no-duplicate-seeds",
  ]);
}

const blockRowName = (title: string): string =>
  `e2e/a.e2e.ts › the review corpus › ${title} › chromium › `;

test("a block's seed counts once, the harness's own hooks are no seed calls, and rows that send none share no group", () => {
  const { err, out, status } = seedBudgets(blockRecords(blockRows));
  expect(err).toEqual([]);
  expect(status).toBe(0);
  expect(out).toEqual(
    expect.arrayContaining([
      "block seeds: 1 block seeded in a target and project, 0 of them more than once",
      "duplicate seed groups: 0 of 6 rows whose seed calls are known",
      `row ${JSON.stringify(blockRowName("reads the corpus"))} (retry 0, ${shard1}): seed phase 1400 ms, 0 seed requests; served 7 requests in 70 ms (35 ms in the database), 7 of them in 70 ms from the test's own process`,
      `row ${JSON.stringify(blockRowName("keeps the corpus"))} (retry 0, ${shard1}): seed phase 500 ms, 0 seed requests; served 2 requests in 20 ms (10 ms in the database), 2 of them in 20 ms from the test's own process`,
      "budget --seed-requests 2: met, no row sends more than 2 requests before its first page",
      "budget --no-duplicate-seeds: met, no two rows of one spec and project send the same seed calls and open the same first page",
    ])
  );
  const json = run(["--population", population, "--requests", blockRecords(blockRows), "--json"]);
  const seed = JSON.parse(json.out.join("\n")).seed;
  expect(seed.blockSeeds).toBe(1);
  expect(seed.repeatedBlocks).toEqual([]);
  expect(
    seed.attempts
      .filter((attempt: { target: string }) => attempt.target === shard1)
      .map((attempt: { blockState: boolean }) => attempt.blockState)
  ).toEqual([true, true, true]);
});

test("a block seeded in every row, from a beforeEach, fails both seed budgets and is named", () => {
  // The control of the block's seed counting once: the same step, run in each row's hooks.
  const everyRow = blockRows.map(
    (row): FixtureRow => ({
      ...blockRow(row.title, row.start, true),
      hooksMs: 1100,
      requests: [...seedCalls, ...shifted(restoreCalls, 1100)],
      steps: [
        { at: 0, inHooks: true, ms: 900, title: `blockState seed ${corpus}` },
        { at: 1100, ms: 300, title: `blockState restore ${corpus}` },
        { at: 1500, ms: 300, subtitle: "/issues/CORE-1", title: "Navigate" },
      ],
    })
  );
  const { err, status } = seedBudgets(blockRecords(everyRow));
  expect(status).toBe(1);
  expect(err).toEqual(
    expect.arrayContaining([
      `budget --seed-requests 2: passed by 2 rows; the most, 3, by ${JSON.stringify(blockRowName("keeps the corpus"))} (retry 0)`,
      "budget --no-duplicate-seeds: passed, 2 rows are in 1 duplicate seed group, and 1 block is seeded more than once in a target and project",
      `repeated block ${corpus} [chromium] in ${shard1}: seeded 3 times`,
    ])
  );
});

test("a block seeded once in each of two workers is a repeated block", () => {
  const twoWorkers = [...blockRows.slice(0, 2), blockRow("reads the corpus again", 6000, true, 1)];
  const { err, status } = seedBudgets(blockRecords(twoWorkers));
  expect(status).toBe(1);
  expect(err).toEqual(
    expect.arrayContaining([
      "budget --no-duplicate-seeds: passed, 0 rows are in 0 duplicate seed groups, and 1 block is seeded more than once in a target and project",
      `repeated block ${corpus} [chromium] in ${shard1}: seeded 2 times`,
    ])
  );
  // Each worker's first seed is its block's, so no row's seed calls count the seed.
  expect(err.some((line) => line.startsWith("budget --seed-requests"))).toBe(false);
});

test("a product write from a row's hook is still a seed call", () => {
  // The control of the harness hooks' exclusion: three issues made in the second row's
  // beforeEach, beside the same hold and release.
  const written = blockRows.map(
    (row, index): FixtureRow =>
      index === 1
        ? {
            ...row,
            requests: [
              [20, "POST", "/api/v1/issues"],
              [40, "POST", "/api/v1/issues"],
              [60, "POST", "/api/v1/database/_test/forget"],
              [80, "POST", "/api/v1/issues"],
              ...row.requests,
            ],
          }
        : row
  );
  const { err, out, status } = seedBudgets(blockRecords(written));
  expect(status).toBe(1);
  expect(err).toContain(
    `budget --seed-requests 2: passed by 1 row; the most, 3, by ${JSON.stringify(blockRowName("keeps the corpus"))} (retry 0)`
  );
  expect(out).toContain(
    `row ${JSON.stringify(blockRowName("keeps the corpus"))} (retry 0, ${shard1}): seed phase 500 ms, 3 seed requests; served 6 requests in 60 ms (30 ms in the database), 6 of them in 60 ms from the test's own process`
  );
});

// The restore's count (INFRA-8839 plan v39, B0's "Counting the restore"). Each copy's quiesce
// clears the agent-stream replay, so a live view's block publishes it again in the `fakes` step of
// every restore: three publishes here, the same in each row.

/** The three replay publishes, from 0 ms. */
const replayCalls: FixtureRow["requests"] = [
  [0, "POST", "/api/v1/agents/{session_id}/stream/_test/publish"],
  [10, "POST", "/api/v1/agents/{session_id}/stream/_test/publish"],
  [20, "POST", "/api/v1/agents/{session_id}/stream/_test/publish"],
];

/** `rows`, each sending the three publishes `after` ms into its restore step, inside a `fakes`
 *  step there where the restore step still runs then. */
function replayed(rows: readonly FixtureRow[], after: number): FixtureRow[] {
  return rows.map((row) => {
    const restore = row.steps.find((step) => step.title.startsWith("blockState restore "));
    if (restore === undefined) throw new Error(`${row.title} takes no copy`);
    const at = restore.at + after;
    return {
      ...row,
      requests: [...row.requests, ...shifted(replayCalls, at)].sort((a, b) => a[0] - b[0]),
      steps:
        after < restore.ms ? [...row.steps, { at: at - 10, ms: 50, title: "fakes" }] : row.steps,
    };
  });
}

test("the replay published in a row's body before its first page is the row's seed call, and both seed budgets flag it", () => {
  // The control of the restore's count: the same three publishes, sent after the copy's restore
  // step has ended and before the issue page.
  const { err, status } = seedBudgets(blockRecords(replayed(blockRows, 320)));
  expect(status).toBe(1);
  expect(err).toEqual(
    expect.arrayContaining([
      `budget --seed-requests 2: passed by 3 rows; the most, 3, by ${JSON.stringify(blockRowName("reads the corpus"))} (retry 0)`,
      "budget --no-duplicate-seeds: passed, 3 rows are in 1 duplicate seed group",
    ])
  );
});

test("the replay published in a block's restore step, its fakes step included, is in the seed phase and in no row's seed calls", () => {
  const dir = blockRecords(replayed(blockRows, 200));
  const { err, out, status } = seedBudgets(dir);
  expect(err).toEqual([]);
  expect(status).toBe(0);
  expect(out).toEqual(
    expect.arrayContaining([
      "block restores: 9 calls in the restore steps of 3 rows, each in its row's seed phase and in no row's seed calls",
      "duplicate seed groups: 0 of 6 rows whose seed calls are known",
      // The restore step and its publishes lie inside the 500 ms from the hooks' end to the page.
      `row ${JSON.stringify(blockRowName("keeps the corpus"))} (retry 0, ${shard1}): seed phase 500 ms, 0 seed requests; served 5 requests in 50 ms (25 ms in the database), 5 of them in 50 ms from the test's own process`,
      "budget --seed-requests 2: met, no row sends more than 2 requests before its first page",
      "budget --no-duplicate-seeds: met, no two rows of one spec and project send the same seed calls and open the same first page",
    ])
  );
  const json = run(["--population", population, "--requests", dir, "--json"]);
  const seed = JSON.parse(json.out.join("\n")).seed;
  expect(seed.restoreCalls).toBe(9);
  expect(seed.restoreRows).toBe(3);
  const keeps = seed.attempts.find(
    (attempt: { identity: string }) => attempt.identity === blockRowName("keeps the corpus")
  );
  expect(keeps).toMatchObject({ restoreCalls: 3, seedCalls: {}, seedPhaseMs: 500 });
});

test("--requests gives each row's seed phase and calls, the duplicate seed groups, and names the rows whose server log the records lack", () => {
  const { err, out, status } = run([
    "--population",
    population,
    "--report",
    report,
    "--requests",
    shared,
  ]);
  expect(status).toBe(0);
  expect(out).toEqual(
    expect.arrayContaining([
      "seed phase: 3.8 s, 18.3% of row-seconds, over 7 rows",
      "duplicate seed groups: 2 of 6 rows whose seed calls are known",
      "group e2e/a.e2e.ts [chromium]: 2 rows, 3 seed calls (/api/v1/issues x2, /api/v1/issues/{key}/comments x1), first page /issues/:id",
      `row "e2e/a.e2e.ts › opens the issue › chromium › " (retry 0, ${shard1}): seed phase 2000 ms, 3 seed requests; served 4 requests in 270 ms (235 ms in the database), 3 of them in 250 ms from the test's own process`,
      `row "e2e/b.e2e.ts › the board › keeps its order › webkit › " (retry 0, ${shard1}): seed phase 300 ms, 1 seed request; served 1 request in 30 ms (25 ms in the database), 1 of them in 30 ms from the test's own process`,
      `row "e2e/b.e2e.ts › the board › keeps its order › webkit › " (retry 1, ${shard1}): seed phase 0 ms, 0 seed requests; served 1 request in 15 ms (10 ms in the database), 0 of them in 0 ms from the test's own process`,
      `row "e2e/c.stub.e2e.ts › draws the list › stub › " (retry 0, ${shard2}): seed phase 0 ms, 0 seed requests; served 0 requests, a stubbed target has no server`,
      `row "e2e/d.e2e.ts › waits out the clock › chromium-alone › " (retry 0, ${alone}): seed phase 500 ms, seed requests UNKNOWN`,
      `row "e2e/a.e2e.ts › draws the header › iphone › " (retry 0, ${shard1}): seed phase 0 ms, 1 seed request; served 1 request in 10 ms (8 ms in the database), 1 of them in 10 ms from the test's own process`,
    ])
  );
  // Every attempt that ran is a seed row, the 0.3 s iphone row too; the skipped row is no row.
  expect(out.filter((line) => line.startsWith("row ")).length).toBe(8);
  expect(err).toContain(
    `UNKNOWN: ${alone} left no server log for worker 0 (${join(recordOf(shared, 2, "e2e_chromium_alone"), "test.outputs", "dispatch-e2e-record", "workers", "worker-0", "dispatch.log")}), so the seed calls of its 1 row there are not known`
  );

  // A seed measure no read row passes, while a row's calls are unknown, is UNKNOWN, not met.
  const unknown = run([
    "--population",
    population,
    "--report",
    report,
    "--requests",
    shared,
    "--seed-requests",
    "3",
  ]);
  expect(unknown.status).toBe(2);
  expect(unknown.err).toContain(
    "budget --seed-requests 3: UNKNOWN, no row read is over it, but the seed calls of 1 row are not known"
  );
});

test("a report row whose target the population lacks, and a population target with no result, are named", () => {
  const partial = populationWith((targets) => targets.filter((target) => target.label !== alone));
  const fromRecords = run(["--population", partial, "--report", report, "--records", shared]);
  expect(fromRecords.err).toContain(`1 row ran in ${alone}, which the population does not list`);
  expect(fromRecords.out).toContain(`target ${alone} (UNKNOWN): 6.0 row-seconds, 28.8%, 1 row`);

  const fromPopulation = run(["--population", partial, "--report", report]);
  expect(fromPopulation.err).toContain(
    "1 row of e2e/d.e2e.ts [chromium-alone] matches no target of the population"
  );
  expect(fromPopulation.out).toContain("target UNKNOWN (UNKNOWN): 6.0 row-seconds, 28.8%, 1 row");
  expect(fromPopulation.out).toContain("row-seconds 20.8 over 7 rows that ran");

  const noResult = run([
    "--population",
    population,
    "--report",
    reportWith((whole) => ({
      ...whole,
      suites: whole.suites.filter((suite) => (suite as { title: string }).title !== "d.e2e.ts"),
    })),
  ]);
  expect(noResult.err).toContain(
    `the population names ${alone}, which has no result in the rows read`
  );
});

test("without --population the stack is UNKNOWN and the budgets that need it refuse to run", () => {
  const { err, out } = run(["--report", report]);
  expect(out).toContain("stack UNKNOWN: 20.8 row-seconds, 100.0%, 7 rows");
  expect(err).toContain(
    "no --population: each row's stack and target, and which targets owe a result, are not known"
  );
  const refused = run(["--report", report, "--real-budget", "8"]);
  expect(refused.status).toBe(2);
  expect(refused.err.join("\n")).toContain("--real-budget needs --population");
});

test("a blob report that is no zip, and a command line the usage does not take, exit 2", () => {
  const broken = records((copy) =>
    writeFileSync(
      join(
        recordOf(copy, 1, "e2e_full_shard_1"),
        "test.outputs",
        "blob-report",
        "report-full-shard-1.zip"
      ),
      "not a zip"
    )
  );
  const result = run(["--population", population, "--records", broken]);
  expect(result.status).toBe(2);
  expect(result.err.join("\n")).toContain(
    `${join(recordOf(broken, 1, "e2e_full_shard_1"), "test.outputs", "blob-report", "report-full-shard-1.zip")} is no zip`
  );

  for (const args of [
    [],
    ["--population", population],
    ["--report", report, "--budget", "ten"],
    ["--report", report, "--start-budget", "real=5000"],
    ["--report", report, "--wat"],
  ]) {
    const usage = run(args);
    expect({ args, status: usage.status }).toEqual({ args, status: 2 });
    expect(usage.err.join("\n")).toContain("usage: bun e2e/tools/lane-cost.ts");
  }
});
