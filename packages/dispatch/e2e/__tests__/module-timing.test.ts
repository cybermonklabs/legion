/** All subprocesses use the fixture config: no browser, web server, database or real stack.
 * Independent load-hook/evaluation witnesses must fall inside the printed import intervals.
 * The shared invocation supplies the collection, dependency, cache and row-boundary cases. */
import { beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  formatTimingBlock,
  type ModuleTimingBlock,
  type ModuleTimingRecord,
  readModuleTimingRecords,
} from "../tools/module-timing-records";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const config = fileURLToPath(
  new URL("./fixtures/module-timing/playwright.config.ts", import.meta.url)
);
const reader = fileURLToPath(new URL("../tools/module-timing-records.ts", import.meta.url));
const standardRoot = temporaryDirectory("module-timing-standard");
const makeDirectory = temporaryDirectories("module-timing-case");
let invocation = 0;

interface Witness {
  name: string;
  pid: number;
  entryNs: string;
  exitNs: string;
  typesStripped?: boolean;
  sourceLength?: number;
  subscribed?: boolean;
}

interface ReportSuite {
  suites?: ReportSuite[];
  specs?: {
    title: string;
    tests: { results: { duration: number; status: string; workerIndex: number }[] }[];
  }[];
}

interface FixtureRun {
  code: number;
  stdout: string;
  stderr: string;
  blocks: ModuleTimingBlock[];
  events: Witness[];
  report: ReportSuite;
}

async function fixtureRun(
  root: string,
  env: Record<string, string | undefined> = {},
  args: readonly string[] = []
): Promise<FixtureRun> {
  const directory = join(root, `run-${invocation++}`);
  const witnesses = join(directory, "witnesses");
  mkdirSync(witnesses, { recursive: true });
  const heavy = join(root, "runner-heavy.mts");
  const workerHeavy = join(root, "worker-heavy.mts");
  if (!existsSync(heavy)) {
    // Distinct runtime-selected paths give both processes a cold transform. With one shared
    // path Playwright correctly hands the runner's compiled module to its workers instead.
    const source = `${Array.from({ length: 5000 }, (_, i) => `const value${i}: { value: number } = { value: ${i} };`).join("\n")}\nexport const heavy = value4999.value;\n`;
    writeFileSync(heavy, source);
    writeFileSync(workerHeavy, source);
  }
  const report = join(directory, "report.json");
  const run = await runBounded({
    argv: [
      join(dispatchPackage, "node_modules/.bin/playwright"),
      "test",
      "--config",
      config,
      ...args,
    ],
    bound: "short",
    cwd: dispatchPackage,
    env: {
      ...process.env,
      CI: undefined,
      JEST_WORKER_ID: undefined,
      FORCE_COLOR: "0",
      NO_COLOR: undefined,
      TEST_WORKER_INDEX: undefined,
      TEST_PARALLEL_INDEX: undefined,
      GITHUB_ACTIONS: "false",
      DISPATCH_E2E_MODULE_TIMING: "1",
      DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
      GITHUB_RUN_ID: "module-timing-proof",
      GITHUB_RUN_ATTEMPT: "2",
      GITHUB_JOB: "no-browser-proof",
      RUNNER_NAME: "proof-runner",
      GITHUB_SHA: "0123456789abcdef",
      TMPDIR: directory,
      PWTEST_CACHE_DIR: join(root, "transform-cache"),
      MODULE_TIMING_HEAVY: heavy,
      MODULE_TIMING_WORKER_HEAVY: workerHeavy,
      MODULE_TIMING_WITNESSES: witnesses,
      MODULE_TIMING_OUTPUT: join(directory, "output"),
      MODULE_TIMING_REPORT: report,
      MODULE_TIMING_FAIL: undefined,
      MODULE_TIMING_BROKEN: undefined,
      ...env,
    },
    from: import.meta.url,
  });
  writeFileSync(join(directory, "stdout.log"), run.stdout);
  writeFileSync(join(directory, "stderr.log"), run.stderr);
  const events = readdirSync(witnesses).flatMap((name) =>
    readFileSync(join(witnesses, name), "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line) as Witness)
  );
  const enabled =
    !args.includes("--list") &&
    (env.DISPATCH_E2E_MODULE_TIMING !== "0" || env.GITHUB_ACTIONS === "true");
  const blocks = enabled ? readModuleTimingRecords(run.stderr) : [];
  if (enabled) expect(blocks).toHaveLength(1);
  return {
    ...run,
    blocks,
    events,
    report: JSON.parse(
      args.includes("--reporter=json") ? run.stdout : readFileSync(report, "utf8")
    ) as ReportSuite,
  };
}

let standard: FixtureRun;

function block(run: FixtureRun): ModuleTimingBlock {
  const value = run.blocks[0];
  if (!value) throw new Error(`No timing block: ${run.stdout}\n${run.stderr}`);
  return value;
}

function milliseconds(span: { entryNs: string; exitNs: string }): number {
  return Number(BigInt(span.exitNs) - BigInt(span.entryNs)) / 1e6;
}

function containing(records: ModuleTimingRecord[], event: Witness): ModuleTimingRecord {
  const matches = records.filter(
    (item) =>
      item.pid === event.pid &&
      BigInt(item.entryNs) <= BigInt(event.entryNs) &&
      BigInt(item.exitNs) >= BigInt(event.exitNs)
  );
  expect(matches).toHaveLength(1);
  const match = matches[0];
  if (!match) throw new Error(`No containing record for ${event.name}`);
  return match;
}

function reportedRows(
  suite: ReportSuite
): { title: string; duration: number; status: string; workerIndex: number }[] {
  return [
    ...(suite.specs ?? []).flatMap((spec) =>
      spec.tests.flatMap((item) => item.results.map((result) => ({ title: spec.title, ...result })))
    ),
    ...(suite.suites ?? []).flatMap(reportedRows),
  ];
}

function cacheEvidence(directory: string): Record<string, string> {
  const result: Record<string, string> = {};
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) Object.assign(result, cacheEvidence(path));
    else if (entry.name.endsWith(".js")) {
      const text = readFileSync(path, "utf8");
      if (text.includes("value4999"))
        result[path] = createHash("sha256").update(text).digest("hex");
    }
  }
  return result;
}

beforeAll(async () => {
  standard = await fixtureRun(standardRoot);
  expect(standard.code).toBe(0);
}, rowLimit("short"));

test(
  "records runner collection and every worker with execution and CI identities",
  () => {
    const evidence = block(standard);
    expect(evidence.records).toHaveLength(4);
    expect(new Set(evidence.records.map((item) => item.pid)).size).toBe(2);
    expect(evidence.records.filter((item) => item.role === "runner")).toHaveLength(2);
    expect(evidence.records.filter((item) => item.role === "worker")).toHaveLength(2);
    for (const item of evidence.records) {
      expect(item.workerIndex).toBe(item.role === "runner" ? null : 0);
      expect(item.parallelIndex).toBe(item.role === "runner" ? null : 0);
      expect(item.outcome).toBe("settled");
      expect(item.ci).toEqual({
        GITHUB_RUN_ID: "module-timing-proof",
        GITHUB_RUN_ATTEMPT: "2",
        GITHUB_JOB: "no-browser-proof",
        RUNNER_NAME: "proof-runner",
        GITHUB_SHA: "0123456789abcdef",
      });
      expect(item.argv).toEqual(evidence.argv);
      expect(item.argv).toContain("--config");
    }
    console.log("module timing identities", JSON.stringify(evidence.records));
  },
  rowLimit()
);

test(
  "contains the static dependency's awaited evaluation in runner and worker spans",
  () => {
    const awaits = standard.events.filter((event) => event.name === "shared-await");
    expect(awaits).toHaveLength(2);
    for (const event of awaits) {
      expect(milliseconds(event)).toBeGreaterThanOrEqual(200);
      const span = containing(block(standard).records, event);
      expect(span.testFile).toEndWith("first.fixture.ts");
      console.log(
        "module timing awaited",
        JSON.stringify({
          role: span.role,
          dependencyMs: milliseconds(event),
          importMs: milliseconds(span),
        })
      );
    }
  },
  rowLimit()
);

test(
  "contains real TypeScript transformation with fresh and warm caches in both processes",
  async () => {
    const root = makeDirectory("transform");
    expect(existsSync(join(root, "transform-cache"))).toBe(false);
    const fresh = await fixtureRun(root);
    expect(fresh.code).toBe(0);
    const coldCache = cacheEvidence(join(root, "transform-cache"));
    // Playwright deliberately persists transforms only in the runner (common/index.js,
    // getFromCompilationCache). The cold worker transforms its distinct source but writes no
    // cache entry. Prime that source through a real runner import before measuring warm loads.
    expect(Object.keys(coldCache)).toHaveLength(1);
    const primed = await fixtureRun(root, {
      MODULE_TIMING_HEAVY: join(root, "worker-heavy.mts"),
    });
    expect(primed.code).toBe(0);
    const cache = cacheEvidence(join(root, "transform-cache"));
    expect(Object.keys(cache)).toHaveLength(2);
    const warm = await fixtureRun(root);
    expect(warm.code).toBe(0);
    expect(cacheEvidence(join(root, "transform-cache"))).toEqual(cache);
    for (const [temperature, run] of [
      ["fresh", fresh],
      ["warm", warm],
    ] as const) {
      const transforms = run.events.filter((event) => event.name === "transform-load");
      expect(transforms).toHaveLength(2);
      for (const event of transforms) {
        expect(event.typesStripped).toBe(true);
        expect(event.sourceLength).toBeGreaterThan(100_000);
        const span = containing(block(run).records, event);
        console.log(
          "module timing transform",
          JSON.stringify({
            temperature,
            role: span.role,
            transformLoadMs: milliseconds(event),
            importMs: milliseconds(span),
          })
        );
      }
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "charges a shared module only to the first importer in each process",
  () => {
    const records = block(standard).records;
    for (const pid of new Set(records.map((item) => item.pid))) {
      const events = standard.events.filter(
        (event) => event.pid === pid && event.name === "shared-await"
      );
      expect(events).toHaveLength(1);
      const event = events[0];
      if (!event) throw new Error("No shared dependency witness");
      const first = containing(records, event);
      const second = records.find(
        (item) => item.pid === pid && item.testFile.endsWith("second.fixture.ts")
      );
      if (!second) throw new Error("No second importer");
      expect(BigInt(second.entryNs)).toBeGreaterThan(BigInt(event.exitNs));
      expect(first.testFile).toEndWith("first.fixture.ts");
      console.log(
        "module timing shared",
        JSON.stringify({
          role: first.role,
          firstImportMs: milliseconds(first),
          secondImportMs: milliseconds(second),
          evaluations: events.length,
        })
      );
    }
  },
  rowLimit()
);

test(
  "a repeated import uses the real module cache and costs about nothing",
  () => {
    const hits = standard.events.filter((event) => event.name === "cache-hit");
    expect(hits).toHaveLength(2);
    for (const event of hits) {
      const span = containing(block(standard).records, event);
      expect(span.testFile).toEndWith("second.fixture.ts");
      expect(milliseconds(event)).toBeLessThan(50);
      console.log(
        "module timing cache hit",
        JSON.stringify({ role: span.role, cacheHitMs: milliseconds(event) })
      );
    }
  },
  rowLimit()
);

test(
  "records replacement workers after a row fails, with distinct pids and indexes",
  async () => {
    const run = await fixtureRun(makeDirectory("replacement"), { MODULE_TIMING_FAIL: "1" });
    expect(run.code).toBe(1);
    const workers = block(run).records.filter((item) => item.role === "worker");
    const repeated = workers.filter((item) => item.testFile.endsWith("first.fixture.ts"));
    expect(repeated).toHaveLength(2);
    expect(new Set(repeated.map((item) => item.pid)).size).toBe(2);
    expect(repeated.map((item) => item.workerIndex).sort()).toEqual([0, 1]);
    expect(repeated.every((item) => item.parallelIndex === 0)).toBe(true);
    expect(reportedRows(run.report).filter((row) => row.status === "failed")).toHaveLength(1);
    expect(reportedRows(run.report).filter((row) => row.status === "passed")).toHaveLength(2);
    console.log("module timing replacement", JSON.stringify(workers));
  },
  rowLimit("short")
);

test(
  "records only non-overlapping outer test-file spans, never nested dependency spans",
  () => {
    const records = block(standard).records;
    for (const pid of new Set(records.map((item) => item.pid))) {
      const processRecords = records.filter((item) => item.pid === pid);
      expect(processRecords).toHaveLength(2);
      for (let i = 1; i < processRecords.length; i++) {
        const previous = processRecords[i - 1];
        const current = processRecords[i];
        if (!previous || !current) throw new Error("Missing process interval");
        expect(BigInt(previous.exitNs)).toBeLessThanOrEqual(BigInt(current.entryNs));
      }
    }
  },
  rowLimit()
);

test(
  "top-level work is outside every row and absent from Playwright's reported duration",
  () => {
    const records = block(standard).records;
    const rows = standard.events.filter((event) => event.name.endsWith("-row"));
    expect(rows).toHaveLength(3);
    for (const row of rows) {
      for (const item of records.filter((record) => record.pid === row.pid)) {
        expect(
          BigInt(item.exitNs) <= BigInt(row.entryNs) || BigInt(item.entryNs) >= BigInt(row.exitNs)
        ).toBe(true);
      }
    }
    const first = reportedRows(standard.report).find(
      (row) => row.title === "first row excludes module loading"
    );
    if (!first) throw new Error("No first row duration");
    expect(first.status).toBe("passed");
    const work = standard.events.filter((event) => event.name === "top-level-300ms");
    expect(work).toHaveLength(2);
    for (const event of work) {
      const span = containing(records, event);
      expect(milliseconds(event)).toBeGreaterThanOrEqual(290);
      expect(first.duration).toBeLessThan(milliseconds(event));
      console.log(
        "module timing row exclusion",
        JSON.stringify({
          role: span.role,
          topLevelMs: milliseconds(event),
          importMs: milliseconds(span),
          reportedRowMs: first.duration,
        })
      );
    }
    const imports = standard.events.filter((event) => event.name === "row-import");
    expect(imports).toHaveLength(1);
    for (const event of imports) {
      expect(milliseconds(event)).toBeGreaterThanOrEqual(200);
      expect(
        records.some(
          (item) =>
            item.pid === event.pid &&
            BigInt(item.entryNs) <= BigInt(event.exitNs) &&
            BigInt(item.exitNs) >= BigInt(event.entryNs)
        )
      ).toBe(false);
      console.log(
        "module timing row import stays excluded",
        JSON.stringify({ importMs: milliseconds(event), chargedSpans: 0 })
      );
    }
  },
  rowLimit()
);

test(
  "off subscribes to nothing and emits no timing record",
  async () => {
    const run = await fixtureRun(makeDirectory("off"), { DISPATCH_E2E_MODULE_TIMING: "0" });
    expect(run.code).toBe(0);
    expect(run.stdout).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect(run.stderr).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    const subscriptions = run.events.filter((event) => event.name === "subscriptions");
    expect(subscriptions).toHaveLength(2);
    expect(subscriptions.every((event) => event.subscribed === false)).toBe(true);
    expect(() => readModuleTimingRecords(run.stderr)).toThrow("no timing block");
  },
  rowLimit("short")
);

test(
  "a listing never activates the collector and keeps JSON reporter stdout parseable",
  async () => {
    const run = await fixtureRun(makeDirectory("listing"), { GITHUB_ACTIONS: "true" }, [
      "--list",
      "--reporter=json",
    ]);
    expect(run.code).toBe(0);
    expect(run.stdout).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect(run.stderr).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect((JSON.parse(run.stdout) as ReportSuite).suites).toHaveLength(2);
    const subscriptions = run.events.filter((event) => event.name === "subscriptions");
    expect(subscriptions).toHaveLength(1);
    expect(subscriptions.every((event) => event.subscribed === false)).toBe(true);
  },
  rowLimit("short")
);

test(
  "a non-list run keeps timing off stdout and leaves JSON reporter stdout parseable",
  async () => {
    const run = await fixtureRun(makeDirectory("json-stdout"), { GITHUB_ACTIONS: "true" }, [
      "--reporter=json",
    ]);
    expect(run.code).toBe(0);
    expect(run.stdout).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect(reportedRows(JSON.parse(run.stdout) as ReportSuite)).toHaveLength(3);
    expect(block(run).records).toHaveLength(4);
  },
  rowLimit("short")
);

test(
  "the reader refuses digest corruption, missing fields and truncated or missing blocks",
  () => {
    const evidence = block(standard);
    expect(() => readModuleTimingRecords(standard.stderr.replace('"settled"', '"failed"'))).toThrow(
      "sha256 mismatch"
    );
    const first = evidence.records[0];
    if (!first) throw new Error("No record to corrupt");
    const missing: Partial<ModuleTimingRecord> = { ...first };
    delete missing.entryNs;
    expect(() =>
      readModuleTimingRecords(formatTimingBlock(evidence, [missing as ModuleTimingRecord]))
    ).toThrow("entryNs");
    const withoutCI: Partial<ModuleTimingRecord> = { ...first };
    delete withoutCI.ci;
    expect(() =>
      readModuleTimingRecords(formatTimingBlock(evidence, [withoutCI as ModuleTimingRecord]))
    ).toThrow();
    expect(() => readModuleTimingRecords(formatTimingBlock(evidence, []))).toThrow(
      "no test-file observations"
    );
    expect(() =>
      readModuleTimingRecords(standard.stderr.split("DISPATCH_E2E_MODULE_TIMING_END")[0] ?? "")
    ).toThrow("truncated block");
    expect(() => readModuleTimingRecords("ordinary job output")).toThrow("no timing block");
  },
  rowLimit()
);

test(
  "GitHub Actions activates it without an entry script and the CLI reads multiple prefixed blocks",
  async () => {
    const root = makeDirectory("actions");
    const run = await fixtureRun(root, {
      GITHUB_ACTIONS: "true",
      DISPATCH_E2E_MODULE_TIMING: undefined,
    });
    expect(run.code).toBe(0);
    expect(block(run).records).toHaveLength(4);
    const timestamped = [standard.stderr, run.stderr]
      .join("\n")
      .split("\n")
      .map((line) => `browser\tRun Playwright\t2026-12-08T12:00:00.000Z ${line}`)
      .join("\n");
    const log = join(root, "job.log");
    writeFileSync(log, timestamped);
    const cli = await runBounded({
      argv: ["bun", reader, log],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
    });
    expect(cli.code).toBe(0);
    expect(JSON.parse(cli.stdout)).toEqual([block(standard), block(run)]);
  },
  rowLimit("short", "short")
);

test(
  "a rejected test-file evaluation records a failed worker import",
  async () => {
    const run = await fixtureRun(makeDirectory("failed-import"), { MODULE_TIMING_BROKEN: "1" });
    expect(run.code).toBe(1);
    const records = block(run).records;
    expect(records).toHaveLength(2);
    expect(records.find((item) => item.role === "runner")?.outcome).toBe("settled");
    expect(records.find((item) => item.role === "worker")?.outcome).toBe("failed");
    console.log("module timing failed import", JSON.stringify(records));
  },
  rowLimit("short")
);
