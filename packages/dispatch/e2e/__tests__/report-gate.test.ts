// Job: Check which Playwright report rows report-gate.ts resolves and judges as violations.
import { beforeAll, describe, expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  type GateOptions,
  judgeReport,
  passingRows,
  type Report,
  type GateResult as Result,
  readReport,
  recordMain,
} from "../tools/report-gate";
import { mainArtifacts } from "../tools/shard-weights";
import { type BoundName, runBounded } from "./bounded-subprocess";

const dispatch = fileURLToPath(new URL("../..", import.meta.url));
const fixtures = fileURLToPath(new URL("./fixtures/report-gate", import.meta.url));
const scratch = temporaryDirectory("report-gate-inventory-");
const makeScratch = temporaryDirectories("report-gate-case-");
const green = join(fixtures, "green.json");
const retry = join(fixtures, "retry.json");
const files = ["rows-jobs.fixture.ts", "rows-nested.fixture.ts", "rows-titles.fixture.ts"];
const titlesFile = files[2];
const nestedFile = files[1];
const jobsFile = files[0];
const casesFile = "rows-cases.fixture.ts";
const importTest = 'import { test } from "@playwright/test";\n';
const key = (...path: string[]) => JSON.stringify(path);
const only = key(casesFile, "the row");

type Pair = [key: string, project: string];

function stage(root: string, names: readonly string[] = []) {
  const source = join(root, "source");
  const lists = join(root, "lists");
  const record = join(root, "slowest.json");
  mkdirSync(source, { recursive: true });
  mkdirSync(lists);
  symlinkSync(join(dispatch, "node_modules"), join(root, "node_modules"), "dir");
  copyFileSync(join(fixtures, "rows.config.ts"), join(source, "playwright.config.ts"));
  for (const name of names) copyFileSync(join(fixtures, name), join(source, name));
  for (const name of ["slow-rows.txt", "timeouts.txt"]) writeFileSync(join(lists, name), "");
  writeJSON(record, { rows: {} });
  return { source, lists, record, listingBound: "fixturePlaywright" as const };
}

function writeJSON(path: string, data: unknown) {
  writeFileSync(path, JSON.stringify(data));
}

function run(bound: BoundName, argv: string[], cwd = dispatch, env = {}) {
  return runBounded({
    argv,
    bound,
    cwd,
    env: { HOME: process.env.HOME, PATH: process.env.PATH, TMPDIR: process.env.TMPDIR, ...env },
    from: import.meta.url,
  });
}

async function checked(bound: BoundName, argv: string[], cwd = dispatch) {
  const result = await run(bound, argv, cwd);
  expect(result.code, result.stdout + result.stderr).toBe(0);
  return result.stdout.trim();
}

function result(specKey: string, ms = 1, tags: string[] = [], status = "passed"): Report {
  const [file, ...titles] = JSON.parse(specKey) as string[];
  const title = titles.pop() as string;
  const path = [file, ...titles];
  const last = path.pop() as string;
  const leaf = {
    title: last,
    specs: [
      {
        title,
        file,
        line: 1,
        tags,
        tests: [{ projectName: "chromium", timeout: 60_000, results: [{ duration: ms, status }] }],
      },
    ],
  };
  return {
    suites: [
      path.reduceRight<Report["suites"][number]>(
        (child, parent) => ({ title: parent, suites: [child] }),
        leaf
      ),
    ],
  };
}

function reports(...parts: Report[]): Report {
  return { suites: parts.flatMap((part) => part.suites) };
}

function save(root: string, name: string, report: Report) {
  const dir = join(root, name);
  mkdirSync(dir, { recursive: true });
  const file = join(dir, "report.json");
  writeJSON(file, report);
  return file;
}

function directory(root: string, ...inputs: Report[]) {
  const parent = join(root, "downloads");
  for (const [index, report] of inputs.entries()) save(parent, String(index), report);
  return parent;
}

function sample(code = 'test("the row", () => {});', root = makeScratch()) {
  const options = stage(root);
  writeFileSync(join(options.source, casesFile), importTest + code);
  return { root, options };
}

function observations(rows: Result["resolved"] | Result["passedOver"]): Pair[] {
  return rows.map((row) => [row.key, row.project]);
}

function inventory(expected: Pair[], resolved: Pair[], passedOver: Pair[]) {
  const remaining = new Map(expected.map((pair) => [JSON.stringify(pair), 0]));
  for (const pair of [...resolved, ...passedOver]) {
    const key = JSON.stringify(pair);
    const count = remaining.get(key);
    if (count === undefined) throw new Error(`Unexpected passing row ${pair.join(" in ")}`);
    remaining.set(key, count + 1);
  }
  const bad = [...remaining].filter(([, count]) => count !== 1);
  if (bad.length > 0) {
    throw new Error(
      bad.map(([pair, count]) => `${JSON.parse(pair).join(" in ")}: ${count} matches`).join("\n")
    );
  }
}

function text(verdict: Result) {
  return verdict.lines.join("\n");
}

function succeeds(verdict: Result) {
  expect(verdict.code, text(verdict)).toBe(0);
}

function refuses(verdict: Result, ...messages: string[]) {
  expect(verdict.code, text(verdict)).toBe(1);
  for (const message of messages) expect(text(verdict)).toContain(message);
}

let inventoryReport: string;
let inventoryVerdict: Result;
let expected: Pair[];
let inventoryOptions: GateOptions;
beforeAll(async () => {
  requireHostTools("jq");
  inventoryOptions = stage(scratch, files);
  inventoryReport = join(scratch, "report.json");
  const runResult = await run("fixturePlaywright", [
    "bunx",
    "playwright",
    "test",
    "--config",
    join(inventoryOptions.source, "playwright.config.ts"),
    "--project=*",
    "--reporter=json",
  ]);
  expect(runResult.code, runResult.stdout + runResult.stderr).toBe(0);
  writeFileSync(inventoryReport, runResult.stdout);
  const keys = await checked("harnessChild", [
    "jq",
    "-r",
    "-f",
    join(fixtures, "expected-keys.jq"),
    inventoryReport,
  ]);
  expected = keys.split("\n").map((line) => JSON.parse(line) as Pair);
  expect(expected.length).toBeGreaterThan(0);
});

beforeAll(async () => {
  inventoryVerdict = await judgeReport(inventoryReport, inventoryOptions);
});

test("the resolver accounts for every passing row of the report", () => {
  inventory(
    expected,
    observations(inventoryVerdict.resolved),
    observations(inventoryVerdict.passedOver)
  );
  expect(inventoryVerdict.passedOver).toEqual([]);
  succeeds(inventoryVerdict);
});

test("inventory plant: a dropped passing row is named by the comparison", () => {
  const resolved = observations(inventoryVerdict.resolved);
  inventory(expected, resolved, []);
  const [removed, ...kept] = resolved;
  expect(() => inventory(expected, kept, [])).toThrow(`${removed.join(" in ")}: 0 matches`);
});

test("inventory plant: removing a fixture file from the listing names all its keys", async () => {
  const options = stage(
    makeScratch(),
    files.filter((file) => file !== titlesFile)
  );
  const verdict = await judgeReport(inventoryReport, { ...options, earlierTree: true });
  inventory(expected, observations(verdict.resolved), observations(verdict.passedOver));
  const missing = expected.filter(([key]) => key.includes(titlesFile));
  expect(missing).toHaveLength(12);
  expect(observations(verdict.passedOver).sort()).toEqual(missing.sort());
  for (const [key] of missing) expect(text(verdict)).toContain(key);
  succeeds(verdict);
});

test("a merged report's rows are its passing results, pooled over projects and retries, a failed attempt counting for nothing", async () => {
  const rows = passingRows(await readReport(green));
  expect(rows.size).toBe(6);
  const pooled = rows.get(
    key(
      "agent-live-views.e2e.ts",
      "a pinned agent comes back with its draft, its place and its Jump to latest @phone"
    )
  );
  expect(pooled?.maxMs).toBe(5197);
  expect(pooled?.observations.map((row) => row.project).sort()).toEqual(["chromium", "iphone"]);
  expect(
    rows.get(
      key(
        "address-links.e2e.ts",
        "a bare web address is a link in a document written through the API, as in a comment",
        "after punctuation or an escaped scheme colon @pr"
      )
    )?.maxMs
  ).toBe(5195);
  const capture = await readReport(retry);
  const spec = capture.suites[0].specs?.[0];
  if (!spec) throw new Error("The captured retry row is absent");
  const [failed, passed] = spec.tests[0].results;
  expect([failed.status, passed.status]).toEqual(["failed", "passed"]);
  const [row] = passingRows(capture).values();
  expect(row.maxMs).toBe(passed.duration);
  const withLongerAttempts = {
    ...spec,
    tests: [
      {
        ...spec.tests[0],
        results: [{ ...failed, duration: 95_000 }, { ...passed, duration: 25_000 }, passed],
      },
    ],
  };
  const [pooledRetry] = passingRows({
    suites: [{ ...capture.suites[0], specs: [withLongerAttempts] }],
  }).values();
  expect(pooledRetry.maxMs).toBe(25_000);
});

test("a row with no passing result is judged by no rule", async () => {
  const { root, options } = sample();
  const report = reports(
    result(only),
    result(key("gone.ts", "skipped"), 90_000, [], "skipped"),
    result(key("gone.ts", "failed"), 90_000, [], "failed"),
    result(key("gone.ts", "timed out"), 90_000, [], "timedOut")
  );
  const verdict = await judgeReport(save(root, "run", report), options);
  expect(verdict.resolved.map((row) => row.key)).toEqual([only]);
  expect(verdict.passedOver).toEqual([]);
  succeeds(verdict);
});

test("no report, and a report of no row, print UNKNOWN and fail", async () => {
  const { root, options } = sample();
  for (const path of [
    join(root, "gone"),
    save(root, "empty", result(only, 90_000, [], "failed")),
  ]) {
    refuses(await judgeReport(path, options), "UNKNOWN");
  }
});

for (const [input, mode] of [
  ["one report", "this tree's report"],
  ["a directory holding one", "this tree's report"],
  ["a directory of two or more", "directory of reports"],
] as const) {
  test(`${input} chooses ${mode}`, async () => {
    const { root, options } = sample();
    const report = result(only);
    const file = save(root, "run", report);
    const path =
      input === "one report"
        ? file
        : input === "a directory holding one"
          ? join(root, "run")
          : directory(root, report, report);
    const verdict = await judgeReport(path, options);
    succeeds(verdict);
    expect(text(verdict)).toContain(mode);
  });
}

test("the rows read are counted per job tag, including both sign-in rows and a tag across files", async () => {
  const root = makeScratch();
  const options = stage(root, [jobsFile, titlesFile]);
  writeFileSync(
    join(options.source, jobsFile),
    // census: checks how source is written: reads the staged jobs fixture spec to append a check its listing runs
    readFileSync(join(options.source, jobsFile), "utf8") +
      `
        import { resolve as fixtureResolve } from "node:path";
        const fixtureB = process.env.DISPATCH_E2E_WEB_DIST_B;
        if (fixtureB && fixtureResolve(${JSON.stringify(join(dispatch, "../envoy"))}, fixtureB) !==
            fixtureResolve(${JSON.stringify(dispatch)}, "web/dist")) {
          throw Error("The multiprocess listing's B dist must resolve from envoy to this tree's A dist");
        }
      `
  );
  const report = reports(
    result(key(jobsFile, "stock environment")),
    result(key(jobsFile, "stock environment"), 1, ["job-visual"]),
    result(key(jobsFile, "fake embedder"), 1, ["job-embedder"]),
    result(key(titlesFile, "from identifier"), 1, ["job-embedder"]),
    ...["multiprocess with embedder", "sign-in on Dispatch A", "completion on Dispatch B"].map(
      (title) => result(key(jobsFile, title), 1, ["job-multiprocess"])
    )
  );
  const verdict = await judgeReport(save(root, "run", report), options);
  succeeds(verdict);
  expect(text(verdict)).toContain(
    "Rows read: 6 (no tag: 1, job-visual: 1, job-embedder: 2, job-multiprocess: 3)"
  );
  expect(
    verdict.resolved
      .filter((row) => row.tag === "job-multiprocess")
      .map((row) => row.key)
      .sort()
  ).toEqual(
    ["multiprocess with embedder", "sign-in on Dispatch A", "completion on Dispatch B"]
      .map((title) => key(jobsFile, title))
      .sort()
  );
  expect(verdict.passedOver).toEqual([]);
});

test("a row resolves to its call through the listing after a line is inserted above it", async () => {
  const options = stage(makeScratch(), files);
  const file = join(options.source, titlesFile);
  // census: checks how source is written: reads the staged titles fixture spec to insert a line above its rows
  writeFileSync(file, `// Inserted after the report was taken.\n${readFileSync(file, "utf8")}`);
  const verdict = await judgeReport(inventoryReport, options);
  succeeds(verdict);
  const row = verdict.resolved.find((row) => row.key === key(titlesFile, "from identifier"));
  expect(row?.file.getLineAndCharacterOfPosition(row.call.getStart(row.file)).line).toBe(5);
});

test("two rows of one title in different describe blocks resolve to their own calls", () => {
  succeeds(inventoryVerdict);
  const first = inventoryVerdict.resolved.find(
    (row) => row.key === key(nestedFile, "outer", "inner", "shared title")
  );
  const another = inventoryVerdict.resolved.find(
    (row) => row.key === key(nestedFile, "another describe", "shared title")
  );
  expect(first?.call.getStart(first.file)).toBeNumber();
  expect(another?.call.getStart(another.file)).toBeNumber();
  expect(first?.call).not.toBe(another?.call);
});

test("rows whose titles one call builds from a table each resolve to that call by their whole key", () => {
  succeeds(inventoryVerdict);
  const rows = inventoryVerdict.resolved.filter(
    (row) =>
      row.project === "chromium" &&
      ["first", "second", "third", "fourth"].some((title) => row.key === key(titlesFile, title))
  );
  expect(rows).toHaveLength(4);
  expect(new Set(rows.map((row) => row.call)).size).toBe(1);
  expect(rows[0].call.getText(rows[0].file)).toStartWith("test(row.title,");
});

for (const mode of ["this tree", "earlier tree", "directory"] as const) {
  test(`one title of four that one call builds renamed at the head: its old key ${
    mode === "this tree" ? "fails the gate" : "is passed over"
  } (${mode})`, async () => {
    const root = makeScratch();
    const options = stage(root, files);
    const file = join(options.source, titlesFile);
    const oldKey = key(titlesFile, "fourth");
    // census: checks how source is written: reads the staged titles fixture spec to rename one title its table spells
    writeFileSync(file, readFileSync(file, "utf8").replace('"fourth"', '"renamed"'));
    let path = inventoryReport;
    if (mode === "directory") {
      const report = await readReport(inventoryReport);
      path = directory(root, report, report);
    }
    const verdict = await judgeReport(path, { ...options, earlierTree: mode === "earlier tree" });
    if (mode === "this tree") refuses(verdict, "unresolved source", oldKey);
    else {
      succeeds(verdict);
      expect([...new Set(verdict.passedOver.map((row) => row.key))]).toEqual([oldKey]);
    }
  });
}

for (const earlierTree of [true, false]) {
  test(`a planted test.setTimeout(300_000) in a row titled by an identifier fails the gate (${
    earlierTree ? "earlier tree" : "directory"
  })`, async () => {
    const { root, options } = sample(
      'const title = "the row";\n// SLOW(>=2s): The timeout plant represents a slow passing row.\ntest(title, () => { test.setTimeout(300_000); });'
    );
    const report = result(only, 61_000);
    const path = earlierTree ? save(root, "run", report) : directory(root, report, report);
    refuses(await judgeReport(path, { ...options, earlierTree }), "timeout", only);
  });
}

for (const hasCommit of [true, false]) {
  test(`this tree's report refuses an unresolved passing row ${hasCommit ? "with" : "without"} gitCommit metadata`, async () => {
    const { root, options } = sample();
    const missing = key(casesFile, "gone");
    const report = reports(result(only), result(missing));
    const metadata = hasCommit ? { gitCommit: { hash: "different" } } : {};
    const path = join(root, "report.json");
    writeJSON(path, { ...report, config: { metadata } });
    const verdict = await judgeReport(path, options);
    refuses(verdict, "unresolved source", missing);
    expect(verdict.passedOver).toEqual([]);
  });
}

for (const earlierTree of [true, false]) {
  test(`rows passed over are counted and listed without failure (${
    earlierTree ? "earlier tree" : "directory"
  })`, async () => {
    const { root, options } = sample();
    const missing = key(casesFile, "gone");
    const report = reports(result(only), result(missing, 100_000));
    const path = earlierTree ? save(root, "run", report) : directory(root, report, report);
    const verdict = await judgeReport(path, { ...options, earlierTree });
    succeeds(verdict);
    expect(text(verdict)).toContain("Passed over: 1");
    expect(text(verdict)).toContain(missing);
    expect(verdict.passedOver.map((row) => row.key)).toEqual([missing]);
  });
}

test("a directory holding report.json and report-html/ is one report (single mode)", async () => {
  const { root, options } = sample();
  save(root, "artifact", result(only));
  mkdirSync(join(root, "artifact", "report-html"));
  const verdict = await judgeReport(join(root, "artifact"), options);
  succeeds(verdict);
  expect(text(verdict)).toContain("this tree's report");
});

test("the merge step's command in dispatch-browser-merge-reports.sh passes no --earlier-tree", () => {
  const script = readFileSync(
    new URL("../../../../.github/scripts/dispatch-browser-merge-reports.sh", import.meta.url),
    "utf8"
  );
  const shell = script.replaceAll(/^\s*#.*$/gm, "").replaceAll(/\\\r?\n/g, " ");
  expect(shell, "The merge step has no report gate command").toMatch(
    /^\s*(?:exec\s+)?bun\s+e2e\/tools\/report-gate\.ts\b.+$/m
  );
  expect(shell).not.toContain("--earlier-tree");
});

test("a row of the head's own report that resolves is never passed over", async () => {
  const root = makeScratch();
  const options = stage(root);
  const name = "artifact-dry-run.e2e.ts";
  copyFileSync(join(fixtures, "rows-captured.fixture.ts"), join(options.source, name));
  const report = await readReport(green);
  const verdict = await judgeReport(
    save(root, "run", { suites: report.suites.filter((suite) => suite.title === name) }),
    options
  );
  succeeds(verdict);
  expect(verdict.resolved).toHaveLength(2);
  expect(verdict.passedOver).toEqual([]);
});

const markerCases = [
  [
    "a marker directly above the call, and one above its describe, mark the row",
    '// SLOW(>=2s): Direct.\ntest("direct", () => {});\n// SLOW(>=2s): Inherited.\ntest.describe("group", () => { test("inherited", () => {}); });',
    [["direct"], ["group", "inherited"]],
    [],
  ],
  [
    "a marker above the call with blank or comment-only lines between them still marks the row",
    '// SLOW(>=2s): Reason.\n\n// Another comment.\n/* And a block */\ntest("the row", () => {});',
    [["the row"]],
    [],
  ],
  [
    "a marker with a line of code or another call between it and the row marks nothing",
    '// SLOW(>=2s): Blocked by code.\nconst title = "the row";\ntest(title, () => {});\n// SLOW(>=2s): Only the preceding row.\ntest("the preceding row", () => {});\ntest("next row", () => {});',
    [["the row"], ["next row"]],
    ["the row", "next row"],
  ],
  [
    "a marker-shaped line of a template literal is no marker",
    'const title = `the row\n// SLOW(>=2s): Template text.`;\ntest(title.split("\\n")[0], () => {});',
    [["the row"]],
    ["the row"],
  ],
  [
    "a marker with no reason is no marker",
    '// SLOW(>=2s):  \ntest("the row", () => {});',
    [["the row"]],
    ["the row"],
  ],
  [
    "a marker-shaped line inside a block comment is no marker",
    '/*\n// SLOW(>=2s): Block comment text.\n*/\ntest("the row", () => {});',
    [["the row"]],
    ["the row"],
  ],
  [
    "a marker above a call of a test alias the file defines marks that row, on one line or several, and an unmarked alias row fails",
    'const paneTest = test.extend<{ rig: string }>({ rig: "served" });\n// SLOW(>=2s): The pane draws a whole document first.\npaneTest("marked", () => {});\npaneTest("unmarked", () => {});\n// SLOW(>=2s): The rig serves every address first.\npaneTest(\n  "several lines",\n  () => {}\n);',
    [["marked"], ["unmarked"], ["several lines"]],
    ["unmarked"],
  ],
] as const;

test.each(markerCases)("%s", async (_name, code, paths, failures) => {
  const { root, options } = sample(code);
  const report = reports(...paths.map((path) => result(key(casesFile, ...path), 2000)));
  const verdict = await judgeReport(save(root, "run", report), options);
  if (failures.length === 0) succeeds(verdict);
  else refuses(verdict, "slow row", ...failures.map((title) => key(casesFile, title)));
  const named = paths.filter((path) => text(verdict).includes(key(casesFile, ...path)));
  expect(named.map((path) => path.at(-1))).toEqual([...failures]);
});

const slowCases = [
  [
    "an unmarked row of 1,999 ms passes and one of 2,000 ms fails, naming the row",
    [
      [1999, null, false],
      [2000, null, true],
    ],
  ],
  [
    "single mode: a recorded row is judged by its record",
    [
      [900, 2000, true],
      [3000, 1999, false],
    ],
  ],
  [
    "single mode: a record of 1,200 ms passes at 2,400 ms and fails at 2,401 ms",
    [
      [2400, 1200, false],
      [2401, 1200, true],
    ],
  ],
  [
    "single mode: a record of 800 ms passes at 1,999 ms though more than twice",
    [[1999, 800, false]],
  ],
  [
    "single mode: a row the record does not hold is judged by its report time",
    [[2000, null, true]],
  ],
] as const;

test.each(slowCases)("%s", async (_name, cases) => {
  const { root, options } = sample(cases.map((_, i) => `test("row ${i}", () => {});`).join("\n"));
  const rows = Object.fromEntries(
    cases.flatMap(([, recorded], i) =>
      recorded === null ? [] : [[key(casesFile, `row ${i}`), recorded]]
    )
  );
  writeJSON(options.record, { rows });
  const verdict = await judgeReport(
    save(
      root,
      "run",
      reports(...cases.map(([time], i) => result(key(casesFile, `row ${i}`), time)))
    ),
    options
  );
  expect(verdict.code, text(verdict)).toBe(cases.some(([, , fails]) => fails) ? 1 : 0);
  cases.forEach(([, , fails], i) => {
    expect(text(verdict).includes(key(casesFile, `row ${i}`))).toBe(fails);
  });
});

test("an unmarked row of 2 s or more that the slow-row allow-list names passes", async () => {
  const { root, options } = sample();
  writeFileSync(join(options.lists, "slow-rows.txt"), `${only}\n`);
  succeeds(await judgeReport(save(root, "run", result(only, 2000)), options));
});

test("directory mode takes the slowest passing result across reports and reads no record", async () => {
  const { root, options } = sample();
  writeFileSync(options.record, "not JSON");
  const path = directory(
    root,
    result(only, 1999),
    result(only, 2000),
    result(only, 60_000, [], "timedOut")
  );
  const verdict = await judgeReport(path, options);
  refuses(verdict, "slow row", only, "2000 ms", "Reports read: 3");
  expect(text(verdict)).not.toContain("60000 ms");
});

type TimeoutExpectation = [
  path: string,
  timeout?: number | "timeout not read" | "timeout not read: branches disagree",
  duration?: number,
  allowed?: boolean,
  earlierRecord?: number,
];

type TimeoutForm = {
  name: string;
  source: string;
  rows: TimeoutExpectation[];
};

const slowMarker = "// SLOW(>=2s): The report marks this fixture's passing duration.\n";

function timeoutRow(title = "row", body = "", details?: string) {
  return `${slowMarker}test(${JSON.stringify(title)}, ${details ? `${details}, ` : ""}({}, testInfo) => { ${body} });\n`;
}

function timeoutGroup(title: string, source: string, details?: string) {
  return `test.describe(${JSON.stringify(title)}, ${details ? `${details}, ` : ""}() => {\n${source}});\n`;
}

const slowAnnotation = "{ annotation: { type: 'slow' } }";
const unread = "timeout not read";
const disagree = "timeout not read: branches disagree";
const defaultDuration = 61_000;
const allowedTimeout: TimeoutExpectation = ["allowed", undefined, undefined, true];
const belowThreshold = (path: string): TimeoutExpectation => [path, undefined, 5_000];

function timeoutBodies(
  name: string,
  prefix: string,
  ...cases: [string, string, TimeoutExpectation[1]][]
): TimeoutForm {
  return {
    name,
    source: prefix + cases.map(([title, body]) => timeoutRow(title, body)).join(""),
    rows: cases.map(([title, , expected]) => [title, expected]),
  };
}

const fileTimeouts: [number, TimeoutExpectation[]][] = [
  [1, [["row", 1, 5_000]]],
  [0, [["row", 0], allowedTimeout]],
  [60_000, [["row", 60_000, 5_000]]],
  [120_000, [["first"], ["second"], ["at 60s", 120_000, 60_000], ["above 60s", undefined, 60_001]]],
  [
    300_000,
    [
      ["first", 300_000],
      ["second", 300_000],
    ],
  ],
];

const timeoutForms: TimeoutForm[] = [
  ...fileTimeouts.map(([ms, rows]) => ({
    name: `file-scope test.setTimeout(${ms}) sets a timeout for every row`,
    source: `test.setTimeout(${ms});\n${rows.map(([title]) => timeoutRow(title)).join("")}`,
    rows,
  })),
  {
    name: "describe.configure fails its rows but the nearest inner setter passes",
    source: timeoutGroup(
      "outer",
      `
      test.describe.configure({ timeout: 300_000 });
      ${timeoutRow()}
      ${timeoutGroup("inner", `test.setTimeout(100_000);\n${timeoutRow()}`)}
    `
    ),
    rows: [["outer/row", 300_000], ["outer/inner/row"]],
  },
  {
    name: "describe-scope setTimeout reads a computed imported const from the listing",
    source: `
      import { BIG, TOO_BIG } from "./timeout-values";
      ${timeoutGroup("bounded", `test.setTimeout(BIG);\n${timeoutRow()}`)}
      ${timeoutGroup("excessive", `test.setTimeout(TOO_BIG);\n${timeoutRow()}`)}`,
    rows: [["bounded/row"], ["excessive/row", 300_000]],
  },
  {
    name: "a static slow annotation on a row or its describe triples the timeout",
    source: `${timeoutRow("annotated", "", slowAnnotation)}
      ${timeoutGroup("annotated", timeoutRow(), slowAnnotation)}
      ${timeoutRow("ordinary")}${timeoutGroup("ordinary", timeoutRow())}`,
    rows: [["annotated", 180_000], ["annotated/row", 180_000], ["ordinary"], ["ordinary/row"]],
  },
  {
    name: "describe-scope test.slow() and slow(true) triple; slow(false) sets nothing",
    source: ["", "true, 'r'", "false, 'r'"]
      .map((arg, i) => timeoutGroup(`slow ${i}`, `test.slow(${arg});\n${timeoutRow()}`))
      .join(""),
    rows: [["slow 0/row", 180_000], ["slow 1/row", 180_000], ["slow 2/row"]],
  },
  {
    name: "file-scope slow over describe.configure triples the nearest static timeout",
    source: `test.slow();\n${timeoutGroup("group", `test.describe.configure({ timeout: 120_000 });\n${timeoutRow()}`)}`,
    rows: [["group/row", 360_000, 100_000]],
  },
  {
    name: "describe.configure equal to the project default sets its own; inheriting does not",
    source:
      timeoutGroup("explicit", `test.describe.configure({ timeout: 60_000 });\n${timeoutRow()}`) +
      timeoutRow("inherited"),
    rows: [["explicit/row", 60_000, 5_000], belowThreshold("inherited")],
  },
  ...["test", "testInfo"].flatMap((receiver): TimeoutForm[] => [
    {
      name: `${receiver}.setTimeout in a body sets a short, excessive or default-valued timeout`,
      source: [120_000, 300_000, 60_000]
        .map((ms) => timeoutRow(String(ms), `${receiver}.setTimeout(${ms});`))
        .join(""),
      rows: [["120000"], ["300000", 300_000], ["60000", 60_000, 5_000]],
    },
    {
      name: `${receiver}.setTimeout in a describe's beforeEach sets its rows' timeout`,
      source: [120_000, 300_000]
        .map((ms) =>
          timeoutGroup(
            String(ms),
            `
        test.beforeEach(({}, testInfo) => { ${receiver}.setTimeout(${ms}); });
        ${timeoutRow()}
      `
          )
        )
        .join(""),
      rows: [["120000/row"], ["300000/row", 300_000]],
    },
    {
      name: `${receiver}.slow() in the body triples the timeout; no call sets nothing`,
      source: timeoutRow("slow", `${receiver}.slow();`) + timeoutRow("ordinary"),
      rows: [["slow", 180_000], ["ordinary"]],
    },
    timeoutBodies(
      `${receiver}.slow(false) sets nothing; an unread condition is named`,
      "",
      ["false", `const disabled = false; ${receiver}.slow(disabled, 'r');`, undefined],
      ["true", `${receiver}.slow(1 + 1 === 2, 'r');`, 180_000],
      ["unknown", `${receiver}.slow(testInfo.retry > 0, 'r');`, unread]
    ),
    timeoutBodies(
      `${receiver}[method] folds a const key and refuses an unknown key`,
      "const method = 'setTimeout'; const dynamic = process.env.TIMEOUT_METHOD ?? method;\n",
      ["short", `${receiver}[method](120_000);`, undefined],
      ["long", `${receiver}[method](300_000);`, 300_000],
      ["dynamic short", `${receiver}[dynamic](120_000);`, unread],
      ["dynamic long", `${receiver}[dynamic](300_000);`, unread],
      ["other", `${receiver}['skip'](false);`, undefined]
    ),
  ]),
  {
    name: "slow after a body setter triples the timeout in force",
    source: timeoutRow("row", "test.setTimeout(120_000); test.slow();"),
    rows: [["row", 360_000, 100_000]],
  },
  {
    name: "static slow and a second slow in the body triple only once",
    source: `test.slow();\n${timeoutRow("row", "test.slow();")}`,
    rows: [["row", undefined, 100_000]],
  },
  {
    name: "a body setter after static slow replaces the tripled timeout",
    source: `test.slow();\n${timeoutRow("row", "test.setTimeout(120_000);")}`,
    rows: [["row"]],
  },
  {
    name: "callback-form slow at file or describe scope cannot be read from the source",
    source: timeoutGroup("describe", `test.slow(() => false, 'r');\n${timeoutRow()}`),
    rows: [["describe/row", unread]],
  },
  {
    name: "a file-scope callback slow applies to its row",
    source: `test.slow(() => false, 'r');\n${timeoutRow()}`,
    rows: [["row", unread]],
  },
  {
    name: "an unknown conditional judges all branches and names disagreement",
    source: `for (const flag of [false]) {
      ${timeoutRow("different", "test.setTimeout(flag ? 300_000 : 120_000);")}
      ${timeoutRow("pass", "test.setTimeout(flag ? 120_000 : 100_000);")}
      ${timeoutRow("fail", "test.setTimeout(flag ? 300_000 : 250_000);")}
    }`,
    rows: [["different", disagree], ["pass"], ["fail", 300_000]],
  },
  timeoutBodies(
    "a timeout call under a branch or loop, or in a multiply reached helper, is unread",
    "function set() { test.setTimeout(120_000); }\n",
    ["branch", "if (testInfo.retry) test.slow();", unread],
    ["loop", "for (let i = 0; i < 2; i++) test.setTimeout(120_000);", unread],
    ["reached twice", "set(); set();", unread]
  ),
  {
    name: "beforeAll and afterAll set no row timeout, but beforeEach applies to every row",
    source: `
      test.beforeAll(() => { test.setTimeout(120_000); });
      test.afterAll(() => { test.setTimeout(120_000); });
      ${timeoutRow("outside")}
      test.describe("hook", group);
      function group() {
        test.beforeEach(() => { test.setTimeout(120_000); });
        ${timeoutRow()}${timeoutRow("second")}
      }
    `,
    rows: [
      belowThreshold("outside"),
      ["hook/row", 120_000, 5_000],
      ["hook/second", 120_000, 5_000],
    ],
  },
  {
    name: "outer-to-inner beforeEach order precedes the body and slow triples only once",
    source: `
      test.beforeEach(() => { test.setTimeout(120_000); });
      test.describe("ordered", () => {
        test.beforeEach(() => { test.slow(); });
        ${timeoutRow()}
        ${timeoutRow("last setter", "test.setTimeout(120_000); test.slow();")}
      });`,
    rows: [["ordered/row", 360_000], ["ordered/last setter"]],
  },
  timeoutBodies(
    "same-file and imported setter helpers resolve to their declarations to a fixpoint",
    `
      import { helper } from "./timeout-values";
      function first(info, ms) { second(info, ms); }
      const second = (testInfo, ms) => { testInfo.setTimeout(ms); };
      function useImported(testInfo, ms) { helper(testInfo, ms); }
    `,
    ["local boundary", "first(testInfo, 122_000);", undefined],
    ["local long", "first(testInfo, 300_000);", 300_000],
    ["imported boundary", "useImported(testInfo, 122_000);", undefined],
    ["imported long", "useImported(testInfo, 300_000);", 300_000]
  ),
  timeoutBodies(
    "the checker folds imported numbers, arithmetic and Math.min/max",
    'import { BIG, TOO_BIG } from "./timeout-values";\n',
    ["short", "test.setTimeout(Math.max(BIG - 20_000, +TOO_BIG / 3));", undefined],
    ["long", "test.setTimeout(Math.min(TOO_BIG + 1, BIG * 2));", 240_000]
  ),
  timeoutBodies(
    "Bun evaluates imported tables, a spec const, and a helper argument",
    `
      import { helper, TABLE20, TABLE60 } from "./timeout-values";
      const computed = 60_000 + TABLE60.length * 1_500;
    `,
    ["20 rows", "test.setTimeout(60_000 + TABLE20.length * 1_500);", undefined],
    ["60 rows", "test.setTimeout(60_000 + TABLE60.length * 1_500);", 150_000],
    ["const", "test.setTimeout(computed);", 150_000],
    ["argument", "helper(testInfo, computed);", 150_000]
  ),
  {
    name: "a runtime function argument cannot be evaluated unless the row is allow-listed",
    source: `
      function layoutRowTimeoutMs(route) { return route === 'full' ? 300_000 : 120_000; }
      ${timeoutRow("unread", "test.setTimeout(layoutRowTimeoutMs(testInfo.project.name));")}
      ${timeoutRow("allowed", "test.setTimeout(layoutRowTimeoutMs(testInfo.project.name));")}
    `,
    rows: [["unread", unread], allowedTimeout],
  },
  {
    name: "runtime zero is unbounded unless the timeout allow-list names the row",
    source: timeoutRow("row", "test.setTimeout(0);") + timeoutRow("allowed", "test.setTimeout(0);"),
    rows: [["row", 0], allowedTimeout],
  },
  {
    name: "twice the slowest run passes, one millisecond more fails",
    source:
      timeoutRow("equal", "test.setTimeout(122_000);") +
      timeoutRow("above", "test.setTimeout(122_001);"),
    rows: [["equal"], ["above", 122_001]],
  },
  {
    name: "a planted override fails for a row under 10 s that earlier reports ran at the default",
    source: timeoutRow("row", "test.setTimeout(300_000);"),
    rows: [["row", 300_000, 9_999]],
  },
  {
    name: "single mode takes the larger of record and report; directory takes reports alone",
    source: ["record larger", "report larger"]
      .map((title) => timeoutRow(title, "test.setTimeout(122_000);"))
      .join(""),
    rows: [
      ["record larger", 122_000, 60_000, false, 61_000],
      ["report larger", undefined, 61_000, false, 60_000],
    ],
  },
];

function timeoutFixture(root: string) {
  const options = stage(root);
  copyFileSync(join(fixtures, "timeouts.config.ts"), join(options.source, "playwright.config.ts"));
  return options;
}

function writeTimeoutFixture(options: GateOptions, file: string, code: string) {
  writeFileSync(join(options.source, file), importTest + code);
}

async function runTimeoutFixtures({ source }: GateOptions) {
  const config = join(source, "playwright.config.ts");
  return JSON.parse(
    await checked("fixturePlaywright", [
      "bunx",
      "playwright",
      "test",
      "--config",
      config,
      "--reporter=json",
    ])
  ) as Report;
}

test("two independent timeout expressions start before either evaluation completes", async () => {
  const root = makeScratch();
  const options = timeoutFixture(root);
  const file = "timeouts-concurrent.fixture.ts";
  const pipe = join(root, "evaluators.fifo");
  requireHostTools("mkfifo");
  await checked("harnessChild", ["mkfifo", pipe]);
  for (const [name, peer] of [
    ["first", "second"],
    ["second", "first"],
  ]) {
    writeFileSync(
      join(options.source, `timeout-${name}.ts`),
      `
        import { existsSync, readFileSync, writeFileSync } from "node:fs";
        if (process.versions.bun) {
          writeFileSync(${JSON.stringify(join(options.source, `${name}-started`))}, "");
          ${name === "first" ? `writeFileSync(${JSON.stringify(pipe)}, "ready");` : `readFileSync(${JSON.stringify(pipe)});`}
          if (!existsSync(${JSON.stringify(join(options.source, `${peer}-started`))})) {
            throw Error("The peer evaluator has not started");
          }
          writeFileSync(${JSON.stringify(join(options.source, `${name}-completed`))}, "${peer} started");
        }
        export const TABLE = Array(2).fill(0);
      `
    );
  }
  writeTimeoutFixture(
    options,
    file,
    `
      import { TABLE as FIRST } from "./timeout-first";
      import { TABLE as SECOND } from "./timeout-second";
      ${timeoutRow("first", "test.setTimeout(60_000 + FIRST.length * 30_000);")}
      ${timeoutRow("second", "test.setTimeout(60_000 + SECOND.length * 30_000);")}
    `
  );
  const verdict = await judgeReport(
    save(
      root,
      "run",
      reports(result(key(file, "first"), 5_000), result(key(file, "second"), 5_000))
    ),
    { ...options, earlierTree: true }
  );
  expectTimeout(verdict, key(file, "first"), 120_000);
  expectTimeout(verdict, key(file, "second"), 120_000);
  expect(readFileSync(join(options.source, "first-completed"), "utf8")).toBe("second started");
  expect(readFileSync(join(options.source, "second-completed"), "utf8")).toBe("first started");
});

type FixtureAttempt = NonNullable<Report["suites"][number]["specs"]>[number]["tests"][number];

function timedTests(report: Report) {
  const tests = new Map<string, FixtureAttempt>();
  const visit = (suite: Report["suites"][number], path: string[]) => {
    for (const spec of suite.specs ?? []) tests.set(key(...path, spec.title), spec.tests[0]);
    for (const child of suite.suites ?? []) visit(child, [...path, child.title]);
  };
  for (const suite of report.suites) visit(suite, [suite.title]);
  return tests;
}

const timeoutFile = (index: number) => `timeouts-form-${index}.fixture.ts`;
const timeoutKey = (file: string, path: string) => key(file, ...path.split("/"));
const timeoutModes = ["earlier tree", "directory"] as const;
let timeoutReadings: Result[];

function judgeTimeoutModes(root: string, options: GateOptions, report: Report) {
  return [
    judgeReport(save(root, "earlier", report), { ...options, earlierTree: true }),
    judgeReport(directory(root, report, report), options),
  ] as const;
}

function expectTimeout(verdict: Result, rowKey: string, expected?: TimeoutExpectation[1]) {
  const resolved = verdict.resolved.some((row) => row.key === rowKey);
  expect(resolved, text(verdict)).toBe(true);
  const errors = verdict.lines.filter(
    (line) => line.startsWith("::error::") && line.includes(rowKey)
  );
  expect(errors, text(verdict)).toHaveLength(expected === undefined ? 0 : 1);
  if (expected === undefined) return;
  const reason = typeof expected === "number" ? `timeout: ${expected} ms` : expected;
  expect(errors[0]).toStartWith("::error::timeout:");
  expect(errors[0]).toContain(reason);
}

function baselineTimeoutSource(paths: string[]): string {
  const groups = new Map<string, string[]>();
  let code = "";
  for (const path of paths) {
    const slash = path.indexOf("/");
    if (slash < 0) code += timeoutRow(path);
    else {
      const title = path.slice(0, slash);
      const rows = groups.get(title) ?? [];
      rows.push(path.slice(slash + 1));
      groups.set(title, rows);
    }
  }
  for (const [title, rows] of groups) code += timeoutGroup(title, baselineTimeoutSource(rows));
  return code;
}
let timeoutInput: {
  root: string;
  options: GateOptions;
  report: Report;
};

beforeAll(async () => {
  const root = makeScratch();
  const options = timeoutFixture(root);
  const expectedRows = new Map<string, TimeoutExpectation>();
  for (const [index, form] of timeoutForms.entries()) {
    const file = timeoutFile(index);
    for (const row of form.rows) expectedRows.set(timeoutKey(file, row[0]), row);
    writeTimeoutFixture(options, file, baselineTimeoutSource(form.rows.map(([path]) => path)));
  }
  const report = await runTimeoutFixtures(options);
  const tests = timedTests(report);
  expect([...tests.keys()].sort()).toEqual([...expectedRows.keys()].sort());
  for (const [rowKey, attempt] of tests) {
    expect(attempt.timeout).toBe(60_000);
    expect(attempt.results.map((result) => result.status)).toEqual(["passed"]);
    attempt.results[0].duration = expectedRows.get(rowKey)?.[2] ?? defaultDuration;
  }
  for (const [index, form] of timeoutForms.entries())
    writeTimeoutFixture(options, timeoutFile(index), form.source);
  writeTimeoutFixture(
    options,
    "timeouts-unreported.fixture.ts",
    `
      if (process.argv.includes("--timeout=1")) throw Error("Listed an unreported file");
      ${timeoutRow()}
    `
  );
  writeFileSync(
    join(options.source, "timeout-values.ts"),
    `
      export const BIG = 40_000 * 3, TOO_BIG = 100_000 * 3;
      export const TABLE20 = Array(20).fill(0), TABLE60 = Array(60).fill(0);
      export function helper(testInfo, ms) { testInfo.setTimeout(ms); }
    `
  );
  const allowed = [...expectedRows].filter(([, row]) => row[3]).map(([rowKey]) => rowKey);
  writeFileSync(join(options.lists, "timeouts.txt"), `${allowed.sort().join("\n")}\n`);
  const recorded = [...expectedRows].filter(([, row]) => row[4] !== undefined);
  writeJSON(options.record, {
    rows: Object.fromEntries(recorded.map(([key, row]) => [key, row[4]])),
  });
  timeoutInput = { root, options, report };
});

beforeAll(async () => {
  const { root, options, report } = timeoutInput;
  timeoutReadings = await Promise.all(judgeTimeoutModes(root, options, report));
  for (const verdict of timeoutReadings) {
    // The fixture excluded by the probe would turn this verdict into an unscoped refusal.
    expect(
      verdict.lines.filter(
        (line) => line.startsWith("::error::") && !line.startsWith("::error::timeout:")
      )
    ).toEqual([]);
  }
});

for (const [index, form] of timeoutForms.entries()) {
  for (const [mode, name] of timeoutModes.entries()) {
    test(`timeout: ${form.name} (${name})`, () => {
      for (const [path, expected, , , recorded] of form.rows) {
        const timeout = mode === 0 && recorded !== undefined ? undefined : expected;
        expectTimeout(timeoutReadings[mode], timeoutKey(timeoutFile(index), path), timeout);
      }
    });
  }
}

describe("the real timeout report", () => {
  const root = temporaryDirectory("report-gate-own-timeouts-");
  let options: GateOptions;
  const file = "timeouts-own.fixture.ts";
  const serial = timeoutKey(file, "serial/retry timeout");
  let report: Report;
  let observed: Map<string, FixtureAttempt>;
  let ownPath: string;
  beforeAll(async () => {
    options = timeoutFixture(root);
    writeTimeoutFixture(
      options,
      file,
      `
      import { expect } from "@playwright/test";
      for (const flag of [false, true]) {
        ${slowMarker}test("flag " + flag, () => { test.setTimeout(flag ? 300_000 : 120_000); });
      }
      const method = process.env.TIMEOUT_METHOD ?? 'setTimeout';
      ${timeoutRow("computed short", "testInfo[method](120_000);")}
      ${timeoutRow("computed long", "testInfo[method](300_000);")}
      ${timeoutRow("zero", "testInfo[method](0);")}
      ${timeoutRow("allowed zero", "testInfo[method](0);")}
      test.describe("serial", () => {
        test.describe.configure({ mode: "serial" });
        ${timeoutRow("retry timeout", "test.setTimeout(testInfo.retry === 0 ? 300_000 : 120_000);")}
        ${timeoutRow("fails once", "expect(testInfo.retry).toBe(1);")}
      });
    `
    );
    writeFileSync(join(options.lists, "timeouts.txt"), `${timeoutKey(file, "allowed zero")}\n`);
    report = await runTimeoutFixtures(options);
    observed = timedTests(report);
    const serialResults = observed.get(serial)?.results.map((result) => result.status);
    expect(serialResults).toEqual(["passed", "passed"]);
    const rows = Object.fromEntries([...observed.keys()].map((key) => [key, defaultDuration]));
    writeJSON(options.record, { rows });
    // Keep the real durations for this tree's read; the earlier reads use the adjusted report.
    ownPath = save(root, "own", report);
    for (const attempt of observed.values()) {
      for (const result of attempt.results) {
        if (result.status === "passed") result.duration = defaultDuration;
      }
    }
  });

  test("timeout: this tree's real report decides conditional, computed-member and serial retry timeouts", async () => {
    const [own, ...otherReads] = await Promise.all([
      judgeReport(ownPath, options),
      ...judgeTimeoutModes(root, options, report),
    ]);
    const cases = [
      ["flag false", 120_000, false],
      ["flag true", 300_000, true],
      ["computed short", 120_000, false],
      ["computed long", 300_000, true],
      ["zero", 0, true],
      ["allowed zero", 0, false],
      ["serial/retry timeout", 120_000, false],
    ] as const;
    for (const [path, timeout, fails] of cases) {
      const rowKey = timeoutKey(file, path);
      expect(observed.get(rowKey)?.timeout).toBe(timeout);
      expectTimeout(own, rowKey, fails ? timeout : undefined);
    }
    for (const other of otherReads) {
      expectTimeout(other, serial, disagree);
      expectTimeout(other, timeoutKey(file, "computed short"), unread);
    }
  });
});

describe("the historical timeout report", () => {
  const root = temporaryDirectory("report-gate-history-");
  const otherRoot = temporaryDirectory("report-gate-history-without-");
  const file = "timeouts-history.fixture.ts";
  const code = (body: string) => timeoutRow("removed", body) + timeoutRow("last failed");
  let options: GateOptions;
  let withoutOverride: GateOptions;
  let report: Report;
  let path: string;
  beforeAll(async () => {
    options = timeoutFixture(root);
    withoutOverride = timeoutFixture(otherRoot);
    writeTimeoutFixture(options, file, code("test.setTimeout(120_000);"));
    report = await runTimeoutFixtures(options);
    const lastFailed = timeoutKey(file, "last failed");
    for (const [rowKey, attempt] of timedTests(report)) {
      attempt.results[0].duration = 5_000;
      if (rowKey === lastFailed) {
        attempt.timeout = 300_000;
        attempt.results.push({ status: "failed", duration: 300_000 });
      } else {
        expect(attempt.timeout).toBe(120_000);
      }
    }
    path = save(root, "own", report);
    writeTimeoutFixture(withoutOverride, file, code(""));
  });

  test("timeout: a report-only override marks this tree, earlier reads ignore it, and a last failure uses source", async () => {
    const removed = timeoutKey(file, "removed");
    const lastFailed = timeoutKey(file, "last failed");
    const [withOverride, inThisTree, ...earlierReads] = await Promise.all([
      judgeReport(path, options),
      judgeReport(path, withoutOverride),
      ...judgeTimeoutModes(otherRoot, withoutOverride, report),
    ]);
    expectTimeout(withOverride, removed, 120_000);
    expectTimeout(withOverride, lastFailed);
    expectTimeout(inThisTree, removed, 120_000);
    for (const verdict of earlierReads) {
      succeeds(verdict);
      expectTimeout(verdict, removed);
    }
  });
});

async function baseTree(root: string, options: GateOptions, files: Record<string, string>) {
  await checked("harnessChild", ["git", "init", "-q"], root);
  for (const [name, contents] of Object.entries(files)) {
    writeFileSync(join(options.lists, name), contents);
  }
  if (Object.keys(files).length > 0) {
    await checked(
      "harnessChild",
      ["git", "add", "--", ...Object.keys(files).map((name) => join(options.lists, name))],
      root
    );
  }
  return checked("harnessChild", ["git", "write-tree"], root);
}

describe("the allow-list addition baseline", () => {
  const root = temporaryDirectory("report-gate-addition-");
  let options: GateOptions;
  let base: string;
  beforeAll(async () => {
    ({ options } = sample(undefined, root));
    const old = key(casesFile, "old row");
    base = await baseTree(root, options, { "slow-rows.txt": `${old}\n`, "timeouts.txt": "" });
  });

  test("a key added to either allow-list fails only-shrink, including a same-size swap", async () => {
    for (const name of ["slow-rows.txt", "timeouts.txt"])
      writeFileSync(join(options.lists, name), `${only}\n`);
    const verdict = await judgeReport(save(root, "run", result(only)), {
      ...options,
      base,
      cwd: root,
    });
    refuses(verdict, "only-shrink", "slow-rows.txt", "timeouts.txt", only);
    expect(verdict.lines.filter((line) => line.startsWith("::error::"))).toHaveLength(2);
  });
});

describe("the allow-list removal baseline", () => {
  const root = temporaryDirectory("report-gate-removal-");
  let options: GateOptions;
  let base: string;
  beforeAll(async () => {
    ({ options } = sample(undefined, root));
    base = await baseTree(root, options, {
      "slow-rows.txt": `${only}\n`,
      "timeouts.txt": "",
    });
  });

  test("a key removed from a list, with the row fixed, passes", async () => {
    writeFileSync(join(options.lists, "slow-rows.txt"), "");
    succeeds(await judgeReport(save(root, "run", result(only)), { ...options, base, cwd: root }));
  });
});

describe("a base with no list", () => {
  const root = temporaryDirectory("report-gate-no-base-list-");
  let path: string;
  let opts: GateOptions;
  beforeAll(async () => {
    const { options } = sample(undefined, root);
    path = save(root, "run", result(only));
    const base = await baseTree(root, options, {});
    writeFileSync(join(options.lists, "slow-rows.txt"), `${only}\n`);
    opts = { ...options, base, cwd: root };
  });

  test("runs no comparison and says so", async () => {
    const verdict = await judgeReport(path, opts);
    succeeds(verdict);
    expect(text(verdict)).toContain("only-shrink check did not run");
  });

  test("refuses a head with no list", async () => {
    refuses(await judgeReport(path, { ...opts, lists: join(root, "absent") }), "slow-rows.txt");
  });
});

test("the CLI writes the verdict and errors to the runner summary and exits 2 for usage", async () => {
  const { root, options } = sample();
  const path = save(root, "run", result(only, 2000));
  const summary = join(root, "summary");
  const main = join(dispatch, "e2e/tools/report-gate.ts");
  const red = await run(
    "fixturePlaywright",
    [
      "bun",
      main,
      path,
      "--source",
      options.source,
      "--lists",
      options.lists,
      "--record",
      options.record,
    ],
    dispatch,
    { GITHUB_STEP_SUMMARY: summary }
  );
  expect(red.code, red.stderr + red.stdout).toBe(1);
  expect(red.stdout).toContain(`::error::slow row: ${only}`);
  expect(readFileSync(summary, "utf8")).toBe(red.stdout);
  const usage = await run("harnessChild", ["bun", main, path, "--not-an-option"]);
  expect(usage.code, usage.stderr + usage.stdout).toBe(2);
  expect(usage.stderr).toContain("Usage:");
});

test("record over a directory writes every row's slowest passing result, not failed attempts", async () => {
  const root = makeScratch();
  const earlier = reports(result(only, 1500), result(key(casesFile, "á"), 21));
  const later = reports(
    result(only, 1700, ["job-embedder"]),
    result(only, 9000, [], "failed"),
    result(key(casesFile, "Z"), 22),
    result(key(casesFile, "failed only"), 7000, [], "timedOut")
  );
  save(root, "9", earlier);
  save(root, "10", later);
  const output = await checked("harnessChild", [
    "bun",
    "e2e/tools/report-gate.ts",
    "record",
    "--from",
    root,
  ]);
  const record = JSON.parse(output);
  expect(Object.entries(record.rows)).toEqual([
    [key(casesFile, "Z"), 22],
    [only, 1700],
    [key(casesFile, "á"), 21],
  ]);
  expect(record.source.runs.map(({ run }: { run: string }) => run)).toEqual(["10", "9"]);
});

test("record keeps only green runs of main or its merge queue, the newest 20 distinct", async () => {
  const candidate = (run: number, branch = "main", id = run + 100, expired = false) => ({
    id,
    expired,
    workflow_run: { id: run, head_branch: branch, head_sha: `commit-${run}` },
  });
  const queue = "gh-readonly-queue/main/pr-1";
  const kept = candidate(24, queue);
  const newest = [
    candidate(28, "feature"),
    candidate(27, "gh-readonly-queue/other/pr-1"),
    candidate(26, "main", 126, true),
    candidate(25, queue), // unexpected
    kept,
    candidate(24, queue, 123), // duplicate of the newest artifact of run 24
  ];
  const firstPage = [...newest, ...Array.from({ length: 94 }, () => candidate(23, "feature"))];
  const rest = Array.from({ length: 21 }, (_, index) => candidate(22 - index));
  const pages: number[] = [];
  const artifacts = mainArtifacts((page) => {
    pages.push(page);
    return { artifacts: page === 1 ? firstPage : rest };
  });
  const downloads: number[] = [];
  const record = await recordMain(20, undefined, artifacts, ({ id }, file) => {
    downloads.push(id);
    const report = result(only, id);
    writeJSON(file, { ...report, stats: { unexpected: id === 125 ? 1 : 0, flaky: 1 } });
    return file;
  });
  const accepted = [kept, ...rest.slice(0, 19)];
  expect(pages).toEqual([1, 2]);
  expect(downloads).toEqual([125, ...accepted.map(({ id }) => id)]);
  expect(record.runs).toEqual(
    accepted.map(({ id, workflow_run }) => ({
      run: workflow_run.id,
      commit: workflow_run.head_sha,
      branch: workflow_run.head_branch,
      artifact: id,
    }))
  );
  expect(record.rows.get(only)).toBe(124);
});

test("the record names each run it read", async () => {
  const root = makeScratch();
  save(root, "run-name", result(only));
  const dir = join(root, "run-name");
  const output = await checked("harnessChild", [
    "bun",
    "e2e/tools/report-gate.ts",
    "record",
    "--from",
    dir,
  ]);
  expect(JSON.parse(output)).toEqual({
    source: {
      command: expect.stringContaining("bun e2e/tools/report-gate.ts record --from "),
      read: expect.stringMatching(/^\d{4}-\d\d-\d\dT/),
      runs: [{ run: "run-name", commit: null, branch: null, artifact: null }],
    },
    rows: { [only]: 1 },
  });
});
