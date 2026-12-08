/** All children run serially without browsers, servers or databases. Independent witnesses
 * establish entry-to-settlement coverage; hook membership is never a second billable timer. */
import { beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { valuesTakenAt } from "../playwright-argv";
import {
  ciKeys,
  formatTimingBlock,
  type ModuleTimingBlock,
  type ModuleTimingRecord,
  readModuleTimingRecords,
} from "../tools/module-timing-records";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const fixtures = fileURLToPath(new URL("./fixtures/module-timing/", import.meta.url));
const config = join(fixtures, "playwright.config.ts");
const reader = fileURLToPath(new URL("../tools/module-timing-records.ts", import.meta.url));
const preload = fileURLToPath(new URL("../tools/module-timing-preload.cjs", import.meta.url));
const root = temporaryDirectory("module-timing");
const standardRoot = join(root, "standard");
const transformRoot = join(root, "transform");
const retained = process.env.MODULE_TIMING_PROOF_DIR;
let invocation = 0;
interface Witness {
  name: string;
  pid: number;
  entryNs: string;
  exitNs: string;
  typesStripped?: boolean;
  sourceLength?: number;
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
  refusal?: string;
  directory: string;
}
function retain(name: string, data: string): void {
  if (!retained) return;
  mkdirSync(retained, { recursive: true });
  writeFileSync(join(retained, name), data);
}
async function fixtureRun(
  sourceRoot: string,
  env: Record<string, string | undefined> = {},
  args: readonly string[] = [],
  early = true
): Promise<FixtureRun> {
  const id = invocation++;
  const directory = join(sourceRoot, `run-${id}`);
  const witnesses = join(directory, "witnesses");
  mkdirSync(witnesses, { recursive: true });
  const heavy = join(sourceRoot, "runner-heavy.mts");
  const workerHeavy = join(sourceRoot, "worker-heavy.mts");
  if (!existsSync(heavy)) {
    // Runtime-selected paths give both processes a cold transform. A shared path instead
    // correctly transfers the runner's compiled entry to its worker.
    const source = `${Array.from({ length: 5000 }, (_, i) => `const value${i}: { value: number } = { value: ${i} };`).join("\n")}\nexport const heavy = value4999.value;\n`;
    writeFileSync(heavy, source);
    writeFileSync(workerHeavy, source);
  }
  const report = join(directory, "report.json");
  const childEnv = {
    ...process.env,
    CI: undefined,
    JEST_WORKER_ID: undefined,
    FORCE_COLOR: "0",
    NO_COLOR: undefined,
    TEST_WORKER_INDEX: undefined,
    TEST_PARALLEL_INDEX: undefined,
    GITHUB_ACTIONS: "false",
    DISPATCH_E2E_MODULE_TIMING: "1",
    DISPATCH_E2E_MODULE_TIMING_CI: undefined,
    DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
    GITHUB_RUN_ID: "module-timing-proof",
    GITHUB_RUN_ATTEMPT: "2",
    GITHUB_JOB: "no-browser-proof",
    RUNNER_NAME: "proof-runner",
    GITHUB_SHA: "0123456789abcdef",
    NODE_OPTIONS: `${process.env.NODE_OPTIONS ? `${process.env.NODE_OPTIONS} ` : ""}${early ? `--require ${JSON.stringify(preload)}` : ""}`,
    TMPDIR: directory,
    PWTEST_CACHE_DIR: join(sourceRoot, "transform-cache"),
    MODULE_TIMING_HEAVY: heavy,
    MODULE_TIMING_WORKER_HEAVY: workerHeavy,
    MODULE_TIMING_WITNESSES: witnesses,
    MODULE_TIMING_OUTPUT: join(directory, "output"),
    MODULE_TIMING_REPORT: report,
    MODULE_TIMING_FAIL: undefined,
    MODULE_TIMING_BROKEN: undefined,
    MODULE_TIMING_KILL: undefined,
    MODULE_TIMING_SLEEPS: undefined,
    MODULE_TIMING_GROUPS: undefined,
    MODULE_TIMING_LIFECYCLE: undefined,
    MODULE_TIMING_AMBIGUOUS: undefined,
    MODULE_TIMING_ORDER_SOURCE: undefined,
    ...env,
  };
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
    env: childEnv,
    from: import.meta.url,
  });
  writeFileSync(join(directory, "stdout.log"), run.stdout);
  writeFileSync(join(directory, "stderr.log"), run.stderr);
  retain(`${id}.stdout.log`, run.stdout);
  retain(`${id}.stderr.log`, run.stderr);
  const events = readdirSync(witnesses).flatMap((name) =>
    readFileSync(join(witnesses, name), "utf8")
      .trimEnd()
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as Witness)
  );
  retain(`${id}.witnesses.json`, JSON.stringify(events, null, 2));
  let listing = false;
  for (let index = 0; index < args.length; index++) {
    if (args[index] === "--") break;
    if (args[index] === "--list") listing = true;
    index += valuesTakenAt(args, index);
  }
  const enabled =
    !listing && (childEnv.GITHUB_ACTIONS === "true" || childEnv.DISPATCH_E2E_MODULE_TIMING === "1");
  let blocks: ModuleTimingBlock[] = [];
  let refusal: string | undefined;
  if (enabled) {
    try {
      blocks = readModuleTimingRecords(run.stderr);
    } catch (error) {
      refusal = String(error);
    }
  }
  const result = {
    ...run,
    blocks,
    refusal,
    events,
    directory,
    report: JSON.parse(
      args.includes("--reporter=json")
        ? run.stdout
        : existsSync(report)
          ? readFileSync(report, "utf8")
          : "{}"
    ) as ReportSuite,
  };
  retain(
    `${id}.result.json`,
    JSON.stringify({ code: run.code, args, early, refusal, sourceRoot, directory }, null, 2)
  );
  return result;
}
function block(run: FixtureRun): ModuleTimingBlock {
  const value = run.blocks[0];
  if (!value)
    throw new Error(`No complete timing block (${run.directory}): ${run.refusal ?? run.stderr}`);
  expect(run.blocks).toHaveLength(1);
  return value;
}
function testSpans(run: FixtureRun): ModuleTimingRecord[] {
  return block(run).records.filter((item) => item.phase === "loadTestFile");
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
  if (!match) throw new Error(`No containing span for ${event.name}`);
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
  for (const entry of readdirSync(directory, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile() || !entry.name.endsWith(".js")) continue;
    const file = join(entry.parentPath, entry.name);
    const content = readFileSync(file, "utf8");
    if (content.includes("value4999"))
      result[file] = createHash("sha256").update(content).digest("hex");
  }
  return result;
}
function evidence(
  run: FixtureRun,
  records = block(run).records,
  observations = block(run).observations
): string {
  return formatTimingBlock(block(run), records, observations);
}
function phaseTotal(run: FixtureRun, bucket: "setup" | "teardown"): number {
  return block(run)
    .records.filter((item) => item.billable && item.bucket === bucket)
    .reduce((total, item) => total + milliseconds(item), 0);
}
function noise(a: FixtureRun, b: FixtureRun): number {
  const [left, right] = [a, b].map((run) =>
    block(run)
      .records.filter((item) => item.billable)
      .map((item) => `${item.role}:${item.phase}:${item.testFile}:${item.call}`)
      .sort((x, y) => x.localeCompare(y))
  );
  expect(left).toEqual(right);
  // One invocation, w=1: |setup_A - setup_B| + |teardown_A - teardown_B|.
  // Sum each phase first; per-loader absolutes would change the approved noise formula.
  return (
    Math.abs(phaseTotal(a, "setup") - phaseTotal(b, "setup")) +
    Math.abs(phaseTotal(a, "teardown") - phaseTotal(b, "teardown"))
  );
}
let standard: FixtureRun;
let fresh: FixtureRun;
let warm: FixtureRun;
let corrupt: FixtureRun;
let coldCache: Record<string, string>;
let primedCache: Record<string, string>;
let warmCache: Record<string, string>;
let replacement: FixtureRun;
let grouped: FixtureRun;
let killed: FixtureRun;
let off: FixtureRun;
let unset: FixtureRun;
let listing: FixtureRun;
let jsonStdout: FixtureRun;
let actions: FixtureRun;
let late: FixtureRun;
let failedImport: FixtureRun;
let ambiguousLifecycle: FixtureRun;
let grepList: FixtureRun;
let afterSeparator: FixtureRun;
let configImport: { code: number; stdout: string; stderr: string };
let unrelated: { code: number; stdout: string; stderr: string };
let spike: { code: number; stdout: string; stderr: string };
const orderRuns: FixtureRun[] = [];
const plantedRuns: FixtureRun[] = [];

beforeAll(
  async () => {
    const spikeRoot = join(root, "spike");
    mkdirSync(spikeRoot);
    spike = await runBounded({
      argv: [
        join(dispatchPackage, "node_modules/.bin/playwright"),
        "test",
        "--config",
        fileURLToPath(new URL("./fixtures/worker-exit.config.ts", import.meta.url)),
      ],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
      env: {
        ...process.env,
        ...Object.fromEntries(ciKeys.map((key) => [key, undefined])),
        CI: undefined,
        JEST_WORKER_ID: undefined,
        GITHUB_ACTIONS: "false",
        DISPATCH_E2E_MODULE_TIMING: "1",
        DISPATCH_E2E_MODULE_TIMING_CI: undefined,
        DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
        NODE_OPTIONS: `--require ${JSON.stringify(preload)}`,
        TMPDIR: spikeRoot,
        PWTEST_CACHE_DIR: join(spikeRoot, "cache"),
        WORKER_EXIT_OUTPUT: join(spikeRoot, "output"),
      },
    });
    retain("spike.stdout.log", spike.stdout);
    retain("spike.stderr.log", spike.stderr);
    standard = await fixtureRun(standardRoot, {
      MODULE_TIMING_SLEEPS: "1",
      MODULE_TIMING_LIFECYCLE: "1",
    });
    fresh = await fixtureRun(transformRoot);
    coldCache = cacheEvidence(join(transformRoot, "transform-cache"));
    // Prime the worker's distinct path through a REAL runner import; the observer never warms caches.
    await fixtureRun(transformRoot, {
      MODULE_TIMING_HEAVY: join(transformRoot, "worker-heavy.mts"),
    });
    primedCache = cacheEvidence(join(transformRoot, "transform-cache"));
    warm = await fixtureRun(transformRoot);
    warmCache = cacheEvidence(join(transformRoot, "transform-cache"));
    const entry = Object.keys(coldCache)[0];
    if (!entry) throw new Error("No real transform entry to corrupt");
    // A fixture fault, not collector behavior: keep the valid header but corrupt its payload.
    writeFileSync(entry, `${readFileSync(entry, "utf8")}\n// deliberately corrupted payload\n`);
    corrupt = await fixtureRun(transformRoot);
    replacement = await fixtureRun(join(root, "replacement"), { MODULE_TIMING_FAIL: "1" });
    grouped = await fixtureRun(join(root, "groups"), { MODULE_TIMING_GROUPS: "1" });
    killed = await fixtureRun(join(root, "killed"), { MODULE_TIMING_KILL: "1" });
    off = await fixtureRun(join(root, "off"), { DISPATCH_E2E_MODULE_TIMING: "0" }, [
      "--reporter=json",
    ]);
    unset = await fixtureRun(join(root, "unset"), { DISPATCH_E2E_MODULE_TIMING: undefined }, [
      "--reporter=json",
    ]);
    listing = await fixtureRun(join(root, "listing"), { GITHUB_ACTIONS: "true" }, [
      "--list",
      "--reporter=json",
    ]);
    jsonStdout = await fixtureRun(join(root, "json-stdout"), { GITHUB_ACTIONS: "true" }, [
      "--reporter=json",
    ]);
    actions = await fixtureRun(join(root, "actions"), {
      GITHUB_ACTIONS: "true",
      DISPATCH_E2E_MODULE_TIMING: undefined,
    });
    late = await fixtureRun(join(root, "late"), { GITHUB_ACTIONS: "true" }, [], false);
    failedImport = await fixtureRun(join(root, "failed-import"), { MODULE_TIMING_BROKEN: "1" });
    ambiguousLifecycle = await fixtureRun(join(root, "ambiguous-lifecycle"), {
      MODULE_TIMING_AMBIGUOUS: "1",
    });
    grepList = await fixtureRun(join(root, "grep-list"), {}, ["--grep", "--list"]);
    afterSeparator = await fixtureRun(join(root, "after-separator"), {}, [
      "--",
      "first.fixture.ts",
      "--list",
    ]);
    const configOnly = join(root, "config-only");
    mkdirSync(configOnly);
    configImport = await runBounded({
      // Dynamic import is the subject: it lets the probe count hooks before config evaluation.
      argv: [
        "bun",
        "--eval",
        `const hooks = process.listenerCount("exit"); await import(${JSON.stringify(join(dispatchPackage, "e2e/playwright.config.ts"))}); console.log(JSON.stringify({ handoff: process.env.DISPATCH_E2E_MODULE_TIMING_HANDOFF ?? null, exitHooks: process.listenerCount("exit") - hooks }));`,
      ],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
      env: {
        ...process.env,
        GITHUB_ACTIONS: "true",
        TEST_WORKER_INDEX: undefined,
        DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
        TMPDIR: configOnly,
      },
    });
    unrelated = await runBounded({
      argv: [
        "node",
        "--eval",
        'console.log(JSON.stringify({ handoff: process.env.DISPATCH_E2E_MODULE_TIMING_HANDOFF ?? null, hooks: process.listenerCount("exit") }));',
      ],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
      env: {
        ...process.env,
        GITHUB_ACTIONS: "true",
        DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
        NODE_OPTIONS: `--no-warnings --require ${JSON.stringify(preload)}`,
        TMPDIR: configOnly,
      },
    });
    // Same paths, worker placement, call counts and cache state. Only importer order changes.
    const orderRoot = join(root, "order");
    mkdirSync(orderRoot);
    const source = join(orderRoot, "entry.mts");
    const witnessURL = pathToFileURL(join(fixtures, "witness.ts")).href;
    writeFileSync(
      join(orderRoot, "shared.mts"),
      `import { witness } from ${JSON.stringify(witnessURL)};\nexport const shared = await witness("order-shared", () => 42);\n`
    );
    for (const name of ["a", "b"])
      writeFileSync(
        join(orderRoot, `${name}.mts`),
        `import { shared } from "./shared.mts";\nimport { event } from ${JSON.stringify(witnessURL)};\nevent("importer-${name}", process.hrtime.bigint().toString());\nexport { shared };\n`
      );
    const first = 'await import("./a.mts");\nawait import("./b.mts");\n';
    const second = 'await import("./b.mts");\nawait import("./a.mts");\n';
    for (const [index, content] of [first, first, second, second].entries()) {
      // These dynamic imports intentionally change first-importer ownership, not module membership.
      writeFileSync(source, content);
      orderRuns.push(
        await fixtureRun(orderRoot, {
          MODULE_TIMING_ORDER_SOURCE: pathToFileURL(source).href,
          PWTEST_CACHE_DIR: join(orderRoot, `cache-${index}`),
        })
      );
    }
    // A real monotonic import contrast cannot be proved with a fake clock.
    writeFileSync(
      join(orderRoot, "added.mts"),
      `import { setTimeout } from "node:timers/promises";\nimport { witness } from ${JSON.stringify(witnessURL)};\nawait witness("planted-await-750ms", () => setTimeout(750));\n`
    );
    writeFileSync(source, `${first}await import("./added.mts");\n`);
    for (let index = 0; index < 2; index++) {
      plantedRuns.push(
        await fixtureRun(orderRoot, {
          MODULE_TIMING_ORDER_SOURCE: pathToFileURL(source).href,
          PWTEST_CACHE_DIR: join(orderRoot, `cache-planted-${index}`),
        })
      );
    }
    retain(
      "contrast-sources.json",
      JSON.stringify(
        {
          first,
          second,
          planted: `${first}await import("./added.mts");\n`,
          shared: readFileSync(join(orderRoot, "shared.mts"), "utf8"),
          added: readFileSync(join(orderRoot, "added.mts"), "utf8"),
        },
        null,
        2
      )
    );
    retain("auxiliary.json", JSON.stringify({ configImport, unrelated }, null, 2));
  },
  // 3 probes + 18 direct fixture runs + 4 importer-order runs + 2 planted runs, all serial.
  rowLimit(...Array.from({ length: 27 }, () => "short" as const))
);

test(
  "the original no-browser fixture proves driver and worker loader boundaries",
  () => {
    expect(spike.code).toBe(0);
    const observed = readModuleTimingRecords(spike.stderr)[0];
    expect(
      observed?.records
        .filter((item) => item.phase === "loadTestFile")
        .map((item) => item.role)
        .sort()
    ).toEqual(["runner", "worker"]);
  },
  rowLimit()
);

test(
  "records runner collection and every worker with execution and CI identities",
  () => {
    expect(standard.code).toBe(0);
    const observed = block(standard);
    const records = testSpans(standard);
    expect(new Set(records.map((item) => item.pid)).size).toBe(2);
    expect(records.filter((item) => item.role === "runner")).toHaveLength(2);
    expect(records.filter((item) => item.role === "worker")).toHaveLength(2);
    for (const item of records) {
      expect(item.workerIndex).toBe(item.role === "runner" ? null : 0);
      expect(item.parallelIndex).toBe(item.role === "runner" ? null : 0);
      expect(item.nodeVersion).toMatch(/^v\d+\.\d+\.\d+/);
      expect(item.outcome).toBe("settled");
      expect(item.provenance).toBe("ci");
      expect(item.ci).toEqual({
        GITHUB_RUN_ID: "module-timing-proof",
        GITHUB_RUN_ATTEMPT: "2",
        GITHUB_JOB: "no-browser-proof",
        RUNNER_NAME: "proof-runner",
        GITHUB_SHA: "0123456789abcdef",
      });
      expect(item.argv).toEqual(observed.argv);
    }
  },
  rowLimit()
);

test(
  "the config and its earlier static dependency appear inside each complete config span",
  () => {
    const observed = block(standard);
    const witnesses = standard.events.filter((item) => item.name === "config-static-dependency");
    expect(witnesses).toHaveLength(2);
    for (const witness of witnesses) {
      const span = containing(
        observed.records.filter((item) => item.phase === "config"),
        witness
      );
      for (const name of ["playwright.config.ts", "config-dependency.ts"]) {
        const load = observed.observations.find(
          (item) =>
            item.event === "load-start" &&
            item.pid === witness.pid &&
            item.url?.endsWith(`/${name}`)
        );
        expect(load?.spanId).toBe(span.spanId);
        expect(load?.classification).toBe("measured");
      }
    }
  },
  rowLimit()
);

test(
  "contains static awaited evaluation, real transformation and cached imports in both processes",
  () => {
    for (const event of standard.events.filter((item) => item.name === "shared-await")) {
      expect(milliseconds(event)).toBeGreaterThanOrEqual(200);
      expect(containing(testSpans(standard), event).testFile).toEndWith("first.fixture.ts");
    }
    expect(standard.events.filter((item) => item.name === "shared-await")).toHaveLength(2);
    for (const run of [fresh, warm]) {
      expect(run.code).toBe(0);
      const transforms = run.events.filter((item) => item.name === "transform-load");
      expect(transforms).toHaveLength(2);
      for (const event of transforms) {
        expect(event.typesStripped).toBe(true);
        expect(event.sourceLength).toBeGreaterThan(100_000);
        containing(testSpans(run), event);
      }
    }
    const hits = standard.events.filter((item) => item.name === "cache-hit");
    expect(hits).toHaveLength(2);
    for (const event of hits) {
      expect(containing(testSpans(standard), event).testFile).toEndWith("second.fixture.ts");
      expect(milliseconds(event)).toBeLessThan(50);
    }
  },
  rowLimit()
);

test(
  "fresh, warm and corrupt controls record actual integrity-checked transform-cache results",
  () => {
    expect(Object.keys(coldCache)).toHaveLength(1);
    expect(Object.keys(primedCache)).toHaveLength(2);
    expect(warmCache).toEqual(primedCache);
    for (const [run, state] of [
      [fresh, "miss"],
      [warm, "valid-hit"],
      [corrupt, "invalid"],
    ] as const) {
      expect(run.code).toBe(0);
      const observed = block(run);
      const heavy = observed.observations.filter(
        (item) => item.event === "load-end" && item.url?.endsWith("-heavy.mts")
      );
      expect(heavy).toHaveLength(2);
      expect(heavy.flatMap((item) => item.cache ?? []).some((item) => item.state === state)).toBe(
        true
      );
      expect(observed.observations.filter((item) => item.event === "process-start")).toHaveLength(
        2
      );
    }
    expect(
      block(corrupt).observations.some(
        (item) => item.event === "process-start" && item.cacheEntries?.some((entry) => !entry.valid)
      )
    ).toBe(true);
  },
  rowLimit()
);

test(
  "shared modules load once per process, and cached loadTestFile calls remain counted",
  () => {
    const records = testSpans(grouped);
    const workerCalls = records.filter(
      (item) => item.role === "worker" && item.testFile.endsWith("first.fixture.ts")
    );
    expect(workerCalls.length).toBeGreaterThan(1);
    expect(new Set(workerCalls.map((item) => item.pid)).size).toBe(1);
    expect(workerCalls.map((item) => item.call)).toEqual(workerCalls.map((_, index) => index + 1));
    const loads = block(grouped).observations.filter(
      (item) =>
        item.event === "load-start" &&
        item.pid === workerCalls[0]?.pid &&
        item.url?.endsWith("/first.fixture.ts")
    );
    expect(loads).toHaveLength(1);
    for (const pid of new Set(testSpans(standard).map((item) => item.pid))) {
      const events = standard.events.filter(
        (item) => item.pid === pid && item.name === "shared-await"
      );
      expect(events).toHaveLength(1);
      expect(containing(testSpans(standard), events[0] as Witness).testFile).toEndWith(
        "first.fixture.ts"
      );
      expect(
        block(standard).observations.filter(
          (item) =>
            item.event === "load-start" && item.pid === pid && item.url?.endsWith("/shared.ts")
        )
      ).toHaveLength(1);
    }
  },
  rowLimit()
);

test(
  "replacement workers have complete records, distinct pids and actual worker indexes",
  () => {
    expect(replacement.code).toBe(1);
    const workers = testSpans(replacement).filter(
      (item) => item.role === "worker" && item.testFile.endsWith("first.fixture.ts")
    );
    expect(workers).toHaveLength(2);
    expect(new Set(workers.map((item) => item.pid)).size).toBe(2);
    expect(workers.map((item) => item.workerIndex).sort()).toEqual([0, 1]);
    expect(workers.every((item) => item.parallelIndex === 0)).toBe(true);
    expect(
      reportedRows(replacement.report).filter((item) => item.status === "failed")
    ).toHaveLength(1);
    expect(
      reportedRows(replacement.report).filter((item) => item.status === "passed")
    ).toHaveLength(2);
  },
  rowLimit()
);

test(
  "a killed worker's persisted start cannot become complete or empty evidence",
  () => {
    expect(killed.code).not.toBe(0);
    expect(killed.events.some((item) => item.name === "worker-mid-import")).toBe(true);
    expect(killed.stderr).toContain('"event":"span-start"');
    expect(killed.stderr).toContain('"event":"worker-fork"');
    expect(killed.refusal).toContain("missing process completion");
    expect(() => readModuleTimingRecords(killed.stderr)).toThrow("missing process completion");
  },
  rowLimit()
);

test(
  "setup, teardown and reporter imports and execution retain separate measured phases",
  () => {
    const observed = block(standard);
    for (const [name, phase, bucket] of [
      ["global-setup", "global-setup", "setup"],
      ["global-cleanup", "global-setup-cleanup", "teardown"],
      ["global-teardown", "global-teardown", "teardown"],
      ["reporter-end", "reporter-onEnd", "teardown"],
    ] as const) {
      const event = standard.events.find((item) => item.name === name);
      if (!event) throw new Error(`Missing phase witness ${name}`);
      const span = containing(
        observed.records.filter((item) => item.phase === phase),
        event
      );
      expect(span.bucket).toBe(bucket);
      expect(span.billable).toBe(true);
    }
    for (const phase of [
      "global-setup-import",
      "global-teardown-import",
      "reporter-import",
      "worker-fixture-teardown",
    ])
      expect(observed.records.some((item) => item.phase === phase)).toBe(true);
  },
  rowLimit()
);

test(
  "an overlapping setup and teardown module executes but its lifecycle cost remains unknown",
  () => {
    expect(ambiguousLifecycle.code).toBe(0);
    expect(reportedRows(ambiguousLifecycle.report).map((item) => item.status)).toEqual([
      "passed",
      "passed",
      "passed",
    ]);
    expect(ambiguousLifecycle.events.filter((item) => item.name === "global-setup")).toHaveLength(
      2
    );
    expect(ambiguousLifecycle.events.filter((item) => item.name === "global-cleanup")).toHaveLength(
      1
    );
    const file = join(fixtures, "global-setup.ts");
    const reason = `ambiguous lifecycle roles: ${file} is configured for both global setup and global teardown`;
    const prefix = "DISPATCH_E2E_MODULE_TIMING_";
    const payloads = ambiguousLifecycle.stderr
      .split("\n")
      .filter((line) => line.startsWith(prefix))
      .map((line) => {
        const space = line.indexOf(" ");
        return {
          kind: line.slice(prefix.length, space),
          value: JSON.parse(line.slice(space + 1)),
        };
      });
    const header = payloads.find((item) => item.kind === "BEGIN")?.value as
      | ModuleTimingBlock
      | undefined;
    if (!header) throw new Error("No ambiguous lifecycle invocation");
    const records = payloads
      .filter((item) => item.kind === "RECORD")
      .map((item) => item.value) as ModuleTimingBlock["records"];
    const observations = payloads
      .filter((item) => item.kind === "OBSERVATION")
      .map((item) => item.value) as ModuleTimingBlock["observations"];
    expect(
      observations.some((item) => item.event === "process-end" && item.gaps?.includes(reason))
    ).toBe(true);
    expect(new Set(observations.flatMap((item) => item.gaps ?? []))).toEqual(new Set([reason]));
    expect(ambiguousLifecycle.refusal).toContain("unobserved boundary/runtime");
    expect(() => readModuleTimingRecords(ambiguousLifecycle.stderr)).toThrow(
      "unobserved boundary/runtime"
    );
    // Remove only this gap to isolate the refusal's cause, not to produce qualifying evidence.
    const diagnostic = readModuleTimingRecords(
      formatTimingBlock(
        header,
        records,
        observations.map((item) =>
          item.gaps ? { ...item, gaps: item.gaps.filter((gap) => gap !== reason) } : item
        )
      )
    )[0];
    if (!diagnostic) throw new Error("No diagnostic lifecycle block");
    expect(
      diagnostic.records.some((item) => item.testFile === file && item.phase.startsWith("global-"))
    ).toBe(false);
    expect(
      diagnostic.observations.find(
        (item) => item.event === "load-start" && item.url === pathToFileURL(file).href
      )?.classification
    ).toBe("outside");
  },
  rowLimit()
);

test(
  "top-level work stays outside rows, and row-time dynamic imports are never double charged",
  () => {
    const records = testSpans(standard);
    const rows = standard.events.filter((item) => item.name.endsWith("-row"));
    expect(rows).toHaveLength(3);
    for (const row of rows)
      for (const span of records.filter((item) => item.pid === row.pid))
        expect(
          BigInt(span.exitNs) <= BigInt(row.entryNs) || BigInt(span.entryNs) >= BigInt(row.exitNs)
        ).toBe(true);
    const first = reportedRows(standard.report).find(
      (item) => item.title === "first row excludes module loading"
    );
    if (!first) throw new Error("No first row duration");
    const work = standard.events.filter((item) => item.name === "top-level-300ms");
    expect(work).toHaveLength(2);
    for (const event of work) {
      containing(records, event);
      expect(milliseconds(event)).toBeGreaterThanOrEqual(290);
      expect(first.duration).toBeLessThan(milliseconds(event));
    }
    const rowImport = standard.events.find((item) => item.name === "row-import");
    if (!rowImport) throw new Error("No row import witness");
    expect(milliseconds(rowImport)).toBeGreaterThanOrEqual(200);
    const row = containing(
      block(standard).records.filter((item) => item.phase === "row"),
      rowImport
    );
    expect(row.billable).toBe(false);
    const load = block(standard).observations.find(
      (item) => item.event === "load-start" && item.url?.endsWith("/row-dependency.ts")
    );
    expect(load?.spanId).toBe(row.spanId);
    expect(load?.classification).toBe("row");
  },
  rowLimit()
);

test(
  "changing only a shared module's first importer has no contrast beyond observed baseline noise",
  () => {
    const [a1, a2, b1, b2] = orderRuns;
    if (!a1 || !a2 || !b1 || !b2) throw new Error("Missing importer-order samples");
    const firstImporters: string[] = [];
    for (const run of orderRuns) {
      expect(run.code).toBe(0);
      const observed = block(run);
      for (const pid of new Set(testSpans(run).map((item) => item.pid))) {
        const shared = observed.observations.filter(
          (item) =>
            item.event === "resolve" && item.pid === pid && item.url?.endsWith("/order/shared.mts")
        );
        expect(shared.length).toBeGreaterThan(0);
        firstImporters.push(shared[0]?.parentURL ?? "");
        expect(
          observed.observations.filter(
            (item) =>
              item.event === "load-start" &&
              item.pid === pid &&
              item.url?.endsWith("/order/shared.mts")
          )
        ).toHaveLength(1);
        expect(
          run.events.filter((item) => item.pid === pid && item.name === "order-shared")
        ).toHaveLength(1);
      }
    }
    expect(firstImporters.slice(0, 4).every((url) => url.endsWith("/a.mts"))).toBe(true);
    expect(firstImporters.slice(4).every((url) => url.endsWith("/b.mts"))).toBe(true);
    const baselineNoise = noise(a1, a2) + noise(b1, b2);
    const contrast = Math.abs(
      (phaseTotal(a1, "setup") +
        phaseTotal(a2, "setup") -
        phaseTotal(b1, "setup") -
        phaseTotal(b2, "setup")) /
        2
    );
    retain(
      "order-contrast.json",
      JSON.stringify(
        {
          baselineNoise,
          contrast,
          totals: orderRuns.map((run) => ({
            setup: phaseTotal(run, "setup"),
            teardown: phaseTotal(run, "teardown"),
          })),
          firstImporters,
        },
        null,
        2
      )
    );
    expect(contrast).toBeLessThanOrEqual(baselineNoise);
  },
  rowLimit()
);

test(
  "a planted awaited dependency adds its witnessed cost to the same total boundaries",
  () => {
    const base = orderRuns[0];
    const repeat = orderRuns[1];
    if (!base || !repeat) throw new Error("Missing planted base");
    expect(plantedRuns).toHaveLength(2);
    const baselineNoise = noise(base, repeat);
    const comparisons: {
      base: string;
      head: string;
      baseSetup: number;
      baseTeardown: number;
      headSetup: number;
      headTeardown: number;
      contrast: number;
      baselineNoise: number;
      added: number;
    }[] = [];
    for (const head of plantedRuns) {
      expect(head.code).toBe(0);
      const witnesses = head.events.filter((item) => item.name === "planted-await-750ms");
      expect(witnesses).toHaveLength(2);
      for (const event of witnesses) {
        expect(milliseconds(event)).toBeGreaterThanOrEqual(740);
        containing(testSpans(head), event);
      }
      const added = witnesses.reduce((sum, item) => sum + milliseconds(item), 0);
      for (const baseline of [base, repeat]) {
        comparisons.push({
          base: baseline.directory,
          head: head.directory,
          baseSetup: phaseTotal(baseline, "setup"),
          baseTeardown: phaseTotal(baseline, "teardown"),
          headSetup: phaseTotal(head, "setup"),
          headTeardown: phaseTotal(head, "teardown"),
          contrast: phaseTotal(head, "setup") - phaseTotal(baseline, "setup"),
          baselineNoise,
          added,
        });
      }
    }
    // Keep all four comparisons; an average must not hide any failing base/head pair.
    retain("planted-contrast.json", JSON.stringify(comparisons, null, 2));
    for (const comparison of comparisons) {
      expect(comparison.contrast).toBeGreaterThan(comparison.added - comparison.baselineNoise);
    }
  },
  rowLimit()
);

test(
  "contrast invocations start fresh and preserve the runner-to-worker cache transfer",
  () => {
    const profiles = new Map<FixtureRun, Map<string, string[]>>();
    for (const run of [...orderRuns, ...plantedRuns]) {
      const observations = block(run).observations;
      const starts = observations.filter((item) => item.event === "process-start");
      expect(starts.filter((item) => item.role === "runner")).toHaveLength(1);
      expect(starts.find((item) => item.role === "runner")?.cacheEntries).toEqual([]);
      const worker = starts.find((item) => item.role === "worker");
      expect(worker?.cacheEntries?.every((item) => item.valid)).toBe(true);
      const transfers = observations.filter((item) => item.event === "cache-transfer");
      expect(transfers.length).toBeGreaterThan(0);
      for (const transfer of transfers) {
        expect(worker?.cacheEntries?.some((item) => item.path === transfer.codePath)).toBe(true);
      }
      profiles.set(
        run,
        new Map(
          observations
            .filter((item) => item.event === "load-end")
            .map((item) => [
              `${item.role}:${item.url}`,
              (item.cache ?? []).map((entry) => entry.state),
            ])
        )
      );
    }
    const bases = orderRuns.slice(0, 2);
    for (const base of bases) {
      for (const head of plantedRuns) {
        for (const [url, states] of profiles.get(base) ?? []) {
          expect(profiles.get(head)?.get(url)).toEqual(states);
        }
      }
    }
    retain(
      "contrast-caches.json",
      JSON.stringify(
        [...profiles].map(([run, profile]) => ({
          run: run.directory,
          starts: block(run).observations.filter((item) => item.event === "process-start"),
          transfers: block(run).observations.filter((item) => item.event === "cache-transfer"),
          profile: [...profile],
        })),
        null,
        2
      )
    );
  },
  rowLimit()
);

test(
  "off, unset and option-aware listings emit no timing evidence and preserve reporter stdout",
  () => {
    for (const run of [off, unset, listing]) {
      expect(run.code).toBe(0);
      expect(run.stdout).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
      expect(run.stderr).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
      expect((JSON.parse(run.stdout) as ReportSuite).suites).toHaveLength(2);
      expect(() => readModuleTimingRecords(run.stderr)).toThrow("no timing block");
    }
    expect(reportedRows(listing.report)).toEqual([]);
    for (const run of [off, unset, jsonStdout]) {
      expect(run.code).toBe(0);
      expect(run.stdout).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
      const rows = reportedRows(JSON.parse(run.stdout) as ReportSuite);
      expect(rows.map((item) => item.title).sort()).toEqual(
        [
          "first row excludes module loading",
          "a row still runs after the failed row replaces its worker",
          "second file reuses the shared module (--list)",
        ].sort()
      );
      expect(rows.map((item) => item.status)).toEqual(["passed", "passed", "passed"]);
    }
    expect(testSpans(jsonStdout).some((item) => item.role === "worker")).toBe(true);
  },
  rowLimit()
);

test(
  "--list as an option value or after -- does not disable a row run",
  () => {
    expect(grepList.code).toBe(0);
    expect(reportedRows(grepList.report)).toHaveLength(1);
    expect(testSpans(grepList).some((item) => item.role === "worker")).toBe(true);
    expect(afterSeparator.code).toBe(0);
    expect(testSpans(afterSeparator).some((item) => item.role === "worker")).toBe(true);
  },
  rowLimit()
);

test(
  "config-only imports and unrelated preloaded processes create no invocation or exit hook",
  () => {
    expect(configImport.code).toBe(0);
    expect(JSON.parse(configImport.stdout)).toEqual({ handoff: null, exitHooks: 0 });
    expect(configImport.stderr).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect(unrelated.code).toBe(0);
    expect(JSON.parse(unrelated.stdout)).toEqual({ handoff: null, hooks: 0 });
    expect(unrelated.stderr).not.toContain("DISPATCH_E2E_MODULE_TIMING_");
    expect(readdirSync(join(root, "config-only"))).toEqual([]);
  },
  rowLimit()
);

test(
  "late inline activation explicitly refuses pre-registration config and call-count gaps",
  () => {
    expect(late.code).toBe(0);
    expect(late.stderr).toContain('"mode":"late"');
    expect(late.stderr).toContain(
      "config static graph and complete loadTestFile call counts unobserved"
    );
    expect(late.refusal).toContain("incomplete late observation");
  },
  rowLimit()
);

test(
  "a rejected test-file evaluation records a failed complete worker call",
  () => {
    expect(failedImport.code).toBe(1);
    const records = testSpans(failedImport);
    expect(records).toHaveLength(2);
    expect(records.find((item) => item.role === "runner")?.outcome).toBe("settled");
    expect(records.find((item) => item.role === "worker")?.outcome).toBe("failed");
  },
  rowLimit()
);

test(
  "the reader refuses corrupt, truncated, missing and partial boundary or hook evidence",
  () => {
    const observed = block(standard);
    expect(() => readModuleTimingRecords(standard.stderr.replace('"settled"', '"failed"'))).toThrow(
      "sha256 mismatch"
    );
    const first = observed.records[0];
    if (!first) throw new Error("No record to corrupt");
    const missing: Partial<ModuleTimingRecord> = { ...first };
    delete missing.entryNs;
    expect(() =>
      readModuleTimingRecords(evidence(standard, [missing as ModuleTimingRecord]))
    ).toThrow("entryNs");
    const withoutCI: Partial<ModuleTimingRecord> = { ...first };
    delete withoutCI.ci;
    expect(() =>
      readModuleTimingRecords(evidence(standard, [withoutCI as ModuleTimingRecord]))
    ).toThrow("ci");
    expect(() => readModuleTimingRecords(evidence(standard, []))).toThrow("no loader observations");
    expect(() =>
      readModuleTimingRecords(standard.stderr.split("DISPATCH_E2E_MODULE_TIMING_END")[0] ?? "")
    ).toThrow("truncated block");
    expect(() => readModuleTimingRecords("ordinary output")).toThrow("no timing block");
    for (const event of [
      "span-start",
      "load-start",
      "load-end",
      "resolve",
      "process-end",
      "hook-installed",
    ]) {
      const index = observed.observations.findIndex((item) => item.event === event);
      expect(index).toBeGreaterThanOrEqual(0);
      expect(() =>
        readModuleTimingRecords(
          evidence(
            standard,
            observed.records,
            observed.observations.filter((_, at) => at !== index)
          )
        )
      ).toThrow();
    }
    expect(() => readModuleTimingRecords(evidence(standard, observed.records.slice(1)))).toThrow();
  },
  rowLimit()
);

test(
  "the reader refuses missing, invalid, decreasing, misplaced or inconsistent resource evidence",
  () => {
    const observed = block(standard);
    const first = observed.records[0];
    if (!first) throw new Error("No resource snapshot to corrupt");
    const refuse = (change: Partial<ModuleTimingRecord>, reason: string) => {
      expect(() =>
        readModuleTimingRecords(
          evidence(standard, [{ ...first, ...change }, ...observed.records.slice(1)])
        )
      ).toThrow(reason);
    };
    for (const field of ["entryResources", "exitResources"] as const) {
      refuse({ [field]: undefined }, field);
      refuse({ [field]: { ...first[field], atNs: undefined } }, `${field} atNs`);
      refuse({ [field]: { ...first[field], eventLoop: undefined } }, `${field} eventLoop`);
      for (const counter of ["cpuUserUs", "cpuSystemUs"] as const) {
        for (const invalid of [
          undefined,
          null,
          "invalid",
          Number.NaN,
          Number.POSITIVE_INFINITY,
          Number.NEGATIVE_INFINITY,
          -1,
          0.5,
          Number.MAX_SAFE_INTEGER + 1,
        ])
          refuse({ [field]: { ...first[field], [counter]: invalid } }, `${field} CPU`);
        // JSON.stringify maps non-finite numbers to null. Overflow a JSON number instead
        // and re-sign the real block so the reader must refuse an actual Infinity.
        const lines = evidence(standard, [
          { ...first, [field]: { ...first[field], [counter]: null } },
          ...observed.records.slice(1),
        ])
          .trimEnd()
          .split("\n");
        const recordPrefix = "DISPATCH_E2E_MODULE_TIMING_RECORD ";
        const payload = (lines[1] ?? "")
          .slice(recordPrefix.length)
          .replace(`"${counter}":null`, `"${counter}":1e400`);
        expect(JSON.parse(payload)[field][counter]).toBe(Number.POSITIVE_INFINITY);
        lines[1] = `${recordPrefix}${payload}`;
        const digest = createHash("sha256");
        for (const line of lines.slice(0, -1))
          digest.update(line.slice(line.indexOf(" ") + 1)).update("\n");
        lines[lines.length - 1] = (lines.at(-1) ?? "").replace(
          /"sha256":"[a-f0-9]{64}"/,
          `"sha256":"${digest.digest("hex")}"`
        );
        expect(() => readModuleTimingRecords(`${lines.join("\n")}\n`)).toThrow(`${field} CPU`);
      }
    }
    for (const counter of ["cpuUserUs", "cpuSystemUs"] as const)
      refuse(
        {
          entryResources: {
            ...first.entryResources,
            [counter]: first.exitResources[counter] + 1,
          },
        },
        "decreasing CPU counters"
      );
    for (const counter of ["idleMs", "activeMs"] as const)
      refuse(
        {
          entryResources: { ...first.entryResources, eventLoop: { idleMs: 1, activeMs: 1 } },
          exitResources: {
            ...first.exitResources,
            eventLoop: { idleMs: 1, activeMs: 1, [counter]: 0 },
          },
        },
        "decreasing event-loop counters"
      );
    refuse(
      {
        entryResources: { ...first.entryResources, eventLoop: { idleMs: 0, activeMs: 0 } },
        exitResources: { ...first.exitResources, eventLoop: null },
      },
      "decreasing event-loop counters"
    );
    refuse(
      {
        entryResources: {
          ...first.entryResources,
          atNs: (BigInt(first.entryNs) + 1n).toString(),
        },
      },
      "resource snapshot placement"
    );
    refuse(
      {
        exitResources: {
          ...first.exitResources,
          atNs: (BigInt(first.exitNs) - 1n).toString(),
        },
      },
      "resource snapshot placement"
    );
    const start = observed.observations.find(
      (item) => item.event === "span-start" && item.spanId === first.spanId
    );
    if (!start) throw new Error("No resource span start to corrupt");
    expect(() =>
      readModuleTimingRecords(
        evidence(
          standard,
          observed.records,
          observed.observations.map((item) =>
            item === start ? { ...item, entryResources: undefined } : item
          )
        )
      )
    ).toThrow("entryResources");
    expect(() =>
      readModuleTimingRecords(
        evidence(
          standard,
          observed.records,
          observed.observations.map((item) =>
            item === start
              ? {
                  ...item,
                  entryResources: {
                    ...first.entryResources,
                    cpuUserUs: first.entryResources.cpuUserUs + 1,
                  },
                }
              : item
          )
        )
      )
    ).toThrow("span entryResources");
  },
  rowLimit()
);

test(
  "the reader requires explicit CI provenance and accepts a complete all-null local identity",
  () => {
    const observed = block(standard);
    for (const key of ciKeys)
      for (const invalid of [null, ""]) {
        const ci = { ...observed.ci, [key]: invalid };
        expect(() =>
          readModuleTimingRecords(
            formatTimingBlock({ ...observed, ci }, observed.records, observed.observations)
          )
        ).toThrow(key);
      }
    const ci = Object.fromEntries(ciKeys.map((key) => [key, null])) as ModuleTimingBlock["ci"];
    expect(() =>
      readModuleTimingRecords(
        formatTimingBlock({ ...observed, ci }, observed.records, observed.observations)
      )
    ).toThrow("GITHUB_RUN_ID");
    const local = { ci, provenance: "local" as const };
    const localBlock = readModuleTimingRecords(
      formatTimingBlock(
        { ...observed, ...local },
        observed.records.map((item) => ({ ...item, ...local })),
        observed.observations.map((item) => ({ ...item, ...local }))
      )
    );
    expect(localBlock[0]?.provenance).toBe("local");
  },
  rowLimit()
);

test(
  "the reader refuses malformed structure, inconsistent identities and double charging",
  () => {
    const observed = block(standard);
    const lines = evidence(standard).trimEnd().split("\n");
    const begin = lines[0];
    const record = lines[1];
    const end = lines.at(-1);
    if (!begin || !record || !end) throw new Error("Missing block line");
    expect(() => readModuleTimingRecords(`${begin}\n${begin}\n`)).toThrow("nested block");
    expect(() => readModuleTimingRecords(record)).toThrow("record outside block");
    expect(() => readModuleTimingRecords(end)).toThrow("end outside block");
    expect(() =>
      readModuleTimingRecords(
        evidence(standard).replace(/"observations":\d+}\n$/, '"observations":0}\n')
      )
    ).toThrow("record count");
    expect(() =>
      readModuleTimingRecords(`${begin}\nDISPATCH_E2E_MODULE_TIMING_UNKNOWN {}\n`)
    ).toThrow("unknown structured line");
    expect(() =>
      readModuleTimingRecords(`${begin}\nDISPATCH_E2E_MODULE_TIMING_END null\n`)
    ).toThrow("footer");
    const first = observed.records[0];
    if (!first) throw new Error("No span");
    const corruptions: [Partial<ModuleTimingRecord>, string][] = [
      [
        { pid: first.role === "runner" ? observed.runnerPid + 1 : observed.runnerPid },
        "process role",
      ],
      [{ argv: ["different command"] }, "invocation argv"],
      [{ ci: { ...first.ci, GITHUB_JOB: "different" } }, "invocation GITHUB_JOB"],
      [{ entryNs: "2", exitNs: "1" }, "monotonic interval"],
    ];
    for (const [change, reason] of corruptions)
      expect(() =>
        readModuleTimingRecords(
          evidence(standard, [{ ...first, ...change }, ...observed.records.slice(1)])
        )
      ).toThrow(reason);
    const row = observed.records.find((item) => item.bucket === "row");
    if (!row) throw new Error("No row interval");
    const records = observed.records.map((item) =>
      item === row ? { ...item, billable: true } : item
    );
    const observations = observed.observations.map((item) =>
      item.event === "span-start" && item.spanId === row.spanId ? { ...item, billable: true } : item
    );
    expect(() => readModuleTimingRecords(evidence(standard, records, observations))).toThrow(
      "nested/row double charge"
    );
  },
  rowLimit()
);

test(
  "Actions activation and timestamp-prefixed multi-block CLI reading preserve raw evidence",
  async () => {
    expect(actions.code).toBe(0);
    block(actions);
    const log = join(root, "job.log");
    const timestamped = [standard.stderr, actions.stderr]
      .join("\n")
      .split("\n")
      .map((line) => `browser\tRun Playwright\t2026-12-08T12:00:00.000Z ${line}`)
      .join("\n");
    writeFileSync(log, timestamped);
    retain("job.log", timestamped);
    const cli = await runBounded({
      argv: ["bun", reader, log],
      bound: "short",
      cwd: dispatchPackage,
      from: import.meta.url,
    });
    expect(cli.code).toBe(0);
    expect(JSON.parse(cli.stdout)).toEqual([block(standard), block(actions)]);
  },
  rowLimit("short")
);
