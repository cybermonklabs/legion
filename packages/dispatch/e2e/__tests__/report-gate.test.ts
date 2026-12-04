// Job: Check which Playwright report rows the gate resolves, judges and reports as violations.
import { beforeAll, expect, test } from "bun:test";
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
} from "../tools/report-gate";
import { rowLimit, runBounded } from "./bounded-subprocess";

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
  return { source, lists, record };
}

function writeJSON(path: string, data: unknown) {
  writeFileSync(path, JSON.stringify(data));
}

function run(argv: string[], cwd = dispatch, env = {}) {
  return runBounded({
    argv,
    bound: "short",
    cwd,
    env: { HOME: process.env.HOME, PATH: process.env.PATH, TMPDIR: process.env.TMPDIR, ...env },
    from: import.meta.url,
  });
}

async function checked(argv: string[], cwd = dispatch) {
  const result = await run(argv, cwd);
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

function sample(code = 'test("the row", () => {});') {
  const root = makeScratch();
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

let inventoryOptions: GateOptions;
let inventoryReport: string;
let expected: Pair[];
beforeAll(
  async () => {
    requireHostTools("jq");
    inventoryOptions = stage(scratch, files);
    inventoryReport = join(scratch, "report.json");
    const runResult = await run([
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
    expected = (
      await checked(["jq", "-r", "-f", join(fixtures, "expected-keys.jq"), inventoryReport])
    )
      .split("\n")
      .map((line) => JSON.parse(line) as Pair);
    expect(expected.length).toBeGreaterThan(0);
  },
  rowLimit("short", "short")
);

test(
  "the resolver accounts for every passing row of the report",
  async () => {
    const verdict = await judgeReport(inventoryReport, inventoryOptions);
    inventory(expected, observations(verdict.resolved), observations(verdict.passedOver));
    expect(verdict.passedOver).toEqual([]);
    succeeds(verdict);
  },
  rowLimit("listing")
);

test(
  "inventory plant: a dropped passing row is named by the comparison",
  async () => {
    const verdict = await judgeReport(inventoryReport, inventoryOptions);
    const resolved = observations(verdict.resolved);
    inventory(expected, resolved, []);
    const [removed, ...kept] = resolved;
    expect(() => inventory(expected, kept, [])).toThrow(`${removed.join(" in ")}: 0 matches`);
  },
  rowLimit("listing")
);

test(
  "inventory plant: removing a fixture file from the listing names all its keys",
  async () => {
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
  },
  rowLimit("listing")
);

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

test(
  "a row with no passing result is judged by no rule",
  async () => {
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
  },
  rowLimit("listing")
);

test("no report, and a report of no row, print UNKNOWN and fail", async () => {
  const { root, options } = sample();
  for (const path of [
    join(root, "gone"),
    save(root, "empty", result(only, 90_000, [], "failed")),
  ]) {
    refuses(await judgeReport(path, options), "UNKNOWN");
  }
});

test(
  "one report, a directory holding one, and a directory of two or more choose the mode",
  async () => {
    const { root, options } = sample();
    const report = result(only);
    const file = save(root, "run", report);
    const downloads = directory(root, report, report);
    for (const [path, mode] of [
      [file, "this tree's report"],
      [join(root, "run"), "this tree's report"],
      [downloads, "directory of reports"],
    ]) {
      const verdict = await judgeReport(path, options);
      succeeds(verdict);
      expect(text(verdict)).toContain(mode);
    }
  },
  rowLimit("listing", "listing", "listing")
);

test(
  "the rows read are counted in all and per job tag, including both sign-in rows",
  async () => {
    const root = makeScratch();
    const options = stage(root, [jobsFile]);
    const report = reports(
      result(key(jobsFile, "stock environment")),
      result(key(jobsFile, "stock environment"), 1, ["job-visual"]),
      result(key(jobsFile, "fake embedder"), 1, ["job-embedder"]),
      ...["multiprocess with embedder", "sign-in on Dispatch A", "completion on Dispatch B"].map(
        (title) => result(key(jobsFile, title), 1, ["job-multiprocess"])
      )
    );
    const verdict = await judgeReport(save(root, "run", report), options);
    succeeds(verdict);
    expect(text(verdict)).toContain(
      "Rows read: 5 (no tag: 1, job-visual: 1, job-embedder: 1, job-multiprocess: 3)"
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
  },
  rowLimit("listing", "listing", "listing", "listing")
);

test(
  "a row resolves to its call through the listing after a line is inserted above it",
  async () => {
    const options = stage(makeScratch(), files);
    const file = join(options.source, titlesFile);
    writeFileSync(file, `// Inserted after the report was taken.\n${readFileSync(file, "utf8")}`);
    const verdict = await judgeReport(inventoryReport, options);
    succeeds(verdict);
    const row = verdict.resolved.find((row) => row.key === key(titlesFile, "from identifier"));
    expect(row?.file.getLineAndCharacterOfPosition(row.call.getStart(row.file)).line).toBe(5);
  },
  rowLimit("listing")
);

test(
  "two rows of one title in different describe blocks resolve to their own calls",
  async () => {
    const verdict = await judgeReport(inventoryReport, inventoryOptions);
    succeeds(verdict);
    const first = verdict.resolved.find(
      (row) => row.key === key(nestedFile, "outer", "inner", "shared title")
    );
    const another = verdict.resolved.find(
      (row) => row.key === key(nestedFile, "another describe", "shared title")
    );
    expect(first?.call.getStart(first.file)).toBeNumber();
    expect(another?.call.getStart(another.file)).toBeNumber();
    expect(first?.call).not.toBe(another?.call);
  },
  rowLimit("listing")
);

test(
  "rows whose titles one call builds from a table each resolve to that call by their whole key",
  async () => {
    const verdict = await judgeReport(inventoryReport, inventoryOptions);
    succeeds(verdict);
    const rows = verdict.resolved.filter(
      (row) =>
        row.project === "chromium" &&
        ["first", "second", "third", "fourth"].some((title) => row.key === key(titlesFile, title))
    );
    expect(rows).toHaveLength(4);
    expect(new Set(rows.map((row) => row.call)).size).toBe(1);
    expect(rows[0].call.getText(rows[0].file)).toStartWith("test(row.title,");
  },
  rowLimit("listing")
);

test(
  "one title of four that one call builds renamed at the head fails this tree and is passed over in earlier reads",
  async () => {
    const root = makeScratch();
    const options = stage(root, files);
    const file = join(options.source, titlesFile);
    const oldKey = key(titlesFile, "fourth");
    writeFileSync(file, readFileSync(file, "utf8").replace('"fourth"', '"renamed"'));
    refuses(await judgeReport(inventoryReport, options), "unresolved source", oldKey);
    const report = await readReport(inventoryReport);
    for (const [path, earlierTree] of [
      [inventoryReport, true],
      [directory(root, report, report), false],
    ] as const) {
      const verdict = await judgeReport(path, { ...options, earlierTree });
      succeeds(verdict);
      expect([...new Set(verdict.passedOver.map((row) => row.key))]).toEqual([oldKey]);
    }
  },
  rowLimit("listing", "listing", "listing")
);

test(
  "a planted test.setTimeout(300_000) in a row titled by an identifier fails both modes",
  async () => {
    const { root, options } = sample(
      'const title = "the row";\n// SLOW(>=2s): The timeout plant represents a slow passing row.\ntest(title, () => { test.setTimeout(300_000); });'
    );
    const report = result(only, 61_000);
    for (const [path, earlierTree] of [
      [save(root, "run", report), true],
      [directory(root, report, report), false],
    ] as const) {
      refuses(await judgeReport(path, { ...options, earlierTree }), "timeout", only);
    }
  },
  rowLimit("listing", "listing", "listing", "listing")
);

test(
  "this tree's report refuses an unresolved passing row with gitCommit metadata and without it",
  async () => {
    const { root, options } = sample();
    const missing = key(casesFile, "gone");
    const report = reports(result(only), result(missing));
    for (const metadata of [{ gitCommit: { hash: "different" } }, {}]) {
      const path = save(root, "run", { ...report, config: { metadata } });
      const verdict = await judgeReport(path, options);
      refuses(verdict, "unresolved source", missing);
      expect(verdict.passedOver).toEqual([]);
    }
  },
  rowLimit("listing", "listing")
);

test(
  "earlier-tree and directory reads count and list rows passed over without failure",
  async () => {
    const { root, options } = sample();
    const missing = key(casesFile, "gone");
    const report = reports(result(only), result(missing, 100_000));
    for (const [path, earlierTree] of [
      [save(root, "run", report), true],
      [directory(root, report, report), false],
    ] as const) {
      const verdict = await judgeReport(path, { ...options, earlierTree });
      succeeds(verdict);
      expect(text(verdict)).toContain("Passed over: 1");
      expect(text(verdict)).toContain(missing);
      expect(verdict.passedOver.map((row) => row.key)).toEqual([missing]);
    }
  },
  rowLimit("listing", "listing")
);

test(
  "a directory holding report.json and report-html/ is one report (single mode)",
  async () => {
    const { root, options } = sample();
    save(root, "artifact", result(only));
    mkdirSync(join(root, "artifact", "report-html"));
    const verdict = await judgeReport(join(root, "artifact"), options);
    succeeds(verdict);
    expect(text(verdict)).toContain("this tree's report");
  },
  rowLimit("listing")
);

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

test(
  "a row of the head's own report that resolves is never passed over",
  async () => {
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
  },
  rowLimit("listing")
);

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
] as const;

test.each(markerCases)(
  "%s",
  async (_name, code, paths, failures) => {
    const { root, options } = sample(code);
    const report = reports(...paths.map((path) => result(key(casesFile, ...path), 2000)));
    const verdict = await judgeReport(save(root, "run", report), options);
    if (failures.length === 0) succeeds(verdict);
    else refuses(verdict, "slow row", ...failures.map((title) => key(casesFile, title)));
  },
  rowLimit("listing")
);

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

test.each(slowCases)(
  "%s",
  async (_name, cases) => {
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
  },
  rowLimit("listing")
);

test(
  "an unmarked row of 2 s or more that the slow-row allow-list names passes",
  async () => {
    const { root, options } = sample();
    writeFileSync(join(options.lists, "slow-rows.txt"), `${only}\n`);
    succeeds(await judgeReport(save(root, "run", result(only, 2000)), options));
  },
  rowLimit("listing")
);

test(
  "directory mode takes the slowest passing result across reports and reads no record",
  async () => {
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
  },
  rowLimit("listing")
);

async function baseTree(root: string, options: GateOptions, files: Record<string, string>) {
  await checked(["git", "init", "-q"], root);
  for (const [name, contents] of Object.entries(files)) {
    writeFileSync(join(options.lists, name), contents);
  }
  if (Object.keys(files).length > 0) {
    await checked(
      ["git", "add", "--", ...Object.keys(files).map((name) => join(options.lists, name))],
      root
    );
  }
  return checked(["git", "write-tree"], root);
}

test(
  "a key added to either allow-list fails only-shrink, including a same-size swap",
  async () => {
    const { root, options } = sample();
    const old = key(casesFile, "old row");
    const base = await baseTree(root, options, { "slow-rows.txt": `${old}\n`, "timeouts.txt": "" });
    for (const name of ["slow-rows.txt", "timeouts.txt"])
      writeFileSync(join(options.lists, name), `${only}\n`);
    const verdict = await judgeReport(save(root, "run", result(only)), {
      ...options,
      base,
      cwd: root,
    });
    refuses(verdict, "only-shrink", "slow-rows.txt", "timeouts.txt", only);
    expect(verdict.lines.filter((line) => line.startsWith("::error::"))).toHaveLength(2);
  },
  rowLimit("short", "short", "short", "listing")
);

test(
  "a key removed from a list, with the row fixed, passes",
  async () => {
    const { root, options } = sample();
    const base = await baseTree(root, options, {
      "slow-rows.txt": `${only}\n`,
      "timeouts.txt": "",
    });
    writeFileSync(join(options.lists, "slow-rows.txt"), "");
    succeeds(await judgeReport(save(root, "run", result(only)), { ...options, base, cwd: root }));
  },
  rowLimit("short", "short", "short", "listing")
);

test(
  "a base with no list runs no comparison and says so; a head with no list is refused",
  async () => {
    const { root, options } = sample();
    const base = await baseTree(root, options, {});
    writeFileSync(join(options.lists, "slow-rows.txt"), `${only}\n`);
    const path = save(root, "run", result(only));
    const opts = { ...options, base, cwd: root };
    const verdict = await judgeReport(path, opts);
    succeeds(verdict);
    expect(text(verdict)).toContain("only-shrink check did not run");
    refuses(await judgeReport(path, { ...opts, lists: join(root, "absent") }), "slow-rows.txt");
  },
  rowLimit("short", "short", "listing")
);

test(
  "the CLI writes the verdict and errors to the runner summary and exits 2 for usage",
  async () => {
    const { root, options } = sample();
    const path = save(root, "run", result(only, 2000));
    const summary = join(root, "summary");
    const main = join(dispatch, "e2e/tools/report-gate.ts");
    const red = await run(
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
    const usage = await run(["bun", main, path, "--not-an-option"]);
    expect(usage.code, usage.stderr + usage.stdout).toBe(2);
    expect(usage.stderr).toContain("Usage:");
  },
  rowLimit("short", "short")
);
