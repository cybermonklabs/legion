/** Fixture operations shared by the module-timing test groups.
 *  Importing this module registers no hook and starts no child: each caller starts only the runs
 *  its own rows need, one after another, and names each run so its retained evidence never
 *  collides with another group's. */
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { listsRows } from "../playwright-argv";
import {
  type ModuleTimingBlock,
  type ModuleTimingObservation,
  type ModuleTimingRecord,
  readModuleTimingRecords,
} from "../tools/module-timing-records";
import { runBounded } from "./bounded-subprocess";

export const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
export const fixtures = fileURLToPath(new URL("./fixtures/module-timing/", import.meta.url));
export const preload = fileURLToPath(
  new URL("../tools/module-timing-preload.cjs", import.meta.url)
);
export const fixtureCI = {
  GITHUB_RUN_ID: "module-timing-proof",
  GITHUB_RUN_ATTEMPT: "2",
  GITHUB_JOB: "no-browser-proof",
  RUNNER_NAME: "proof-runner",
  GITHUB_SHA: "0123456789abcdef",
};
const config = join(fixtures, "playwright.config.ts");
const heavyDeclarations = 5000;
interface Witness {
  name: string;
  pid: number;
  entryNs: string;
  exitNs: string;
  typesStripped?: boolean;
  sourceLength?: number;
}
interface ReportResult {
  duration: number;
  status: string;
  workerIndex: number;
  errors?: { message?: string }[];
}
export interface ReportSuite {
  suites?: ReportSuite[];
  specs?: { title: string; tests: { results: ReportResult[] }[] }[];
  errors?: { message?: string }[];
}
type Env = Record<string, string | undefined>;
/** The Playwright report variables no fixture child takes from its caller. A caller's value for
 *  any of these would send a child's JSON report away from the stdout or file the helper reads,
 *  or have the child write the caller's last-run file, so `probe` clears them after the `env` its
 *  caller gives and `run` after `process.env`. */
const reportIsolation = Object.freeze({
  PLAYWRIGHT_JSON_OUTPUT_NAME: undefined,
  PLAYWRIGHT_JSON_OUTPUT_FILE: undefined,
  PLAYWRIGHT_LAST_RUN_OUTPUT_FILE: undefined,
});
export interface FixtureRun {
  name: string;
  code: number;
  stdout: string;
  stderr: string;
  blocks: ModuleTimingBlock[];
  events: Witness[];
  report: ReportSuite;
  refusal?: string;
  directory: string;
}
interface RunOptions {
  /** The directory the run's transform cache and heavy sources live in; runs that share it share
   *  that cache. A run of its own by default. */
  sourceRoot?: string;
  env?: Env;
  args?: readonly string[];
  /** Whether the observer is preloaded, as the entry commands do, or left to the config import. */
  early?: boolean;
  /** How many declarations each heavy source holds, the last of the 5,000 that end at the
   *  `value4999` it exports: all of them by default, whose transform the transform-cache rows read,
   *  or one for a run whose rows read no transform and so need not wait for one. Only the run that
   *  first writes `sourceRoot`'s heavy sources reads it; a later run there takes the sources that
   *  run wrote. */
  declarations?: 1 | typeof heavyDeclarations;
}
interface FixtureRuns {
  run(name: string, options?: RunOptions): Promise<FixtureRun>;
  /** Starts `argv` in the package directory under the short bound with the caller's `env` as
   *  given, but for the three Playwright report variables of `reportIsolation`, which it clears,
   *  and retains the child's stdout, stderr and exit code. */
  probe(
    name: string,
    argv: readonly string[],
    env: Env
  ): Promise<{ code: number; stdout: string; stderr: string }>;
  retain(name: string, data: string): void;
}

/** Runs for one group. `root` exists before the first run; `MODULE_TIMING_PROOF_DIR`, where set,
 *  receives each run's raw output, witnesses and metadata as `<group>.<name>.*` as soon as it
 *  ends. */
export function fixtureRuns(options: { group: string; root: string; from: string }): FixtureRuns {
  const { group, root, from } = options;
  const retained = process.env.MODULE_TIMING_PROOF_DIR;
  const names = new Set<string>();
  const retain = (name: string, data: string) => {
    if (!retained) return;
    mkdirSync(retained, { recursive: true });
    writeFileSync(join(retained, `${group}.${name}`), data);
  };
  const claim = (name: string) => {
    if (names.has(name)) throw new Error(`Run name ${name} is used twice in ${group}`);
    names.add(name);
  };
  return {
    retain,
    async probe(name, argv, env) {
      claim(name);
      const run = await runBounded({
        argv,
        bound: "short",
        cwd: dispatchPackage,
        env: { ...env, ...reportIsolation },
        from,
      });
      retain(`${name}.stdout.log`, run.stdout);
      retain(`${name}.stderr.log`, run.stderr);
      retain(`${name}.result.json`, JSON.stringify({ group, name, argv, code: run.code }, null, 2));
      return run;
    },
    async run(
      name,
      {
        sourceRoot = join(root, name),
        env = {},
        args = [],
        early = true,
        declarations = heavyDeclarations,
      } = {}
    ) {
      claim(name);
      const directory = join(sourceRoot, `run-${name}`);
      const witnesses = join(directory, "witnesses");
      mkdirSync(witnesses, { recursive: true });
      const heavy = join(sourceRoot, "runner-heavy.mts");
      const workerHeavy = join(sourceRoot, "worker-heavy.mts");
      if (!existsSync(heavy)) {
        // Runtime-selected paths give both processes a cold transform. A shared path instead
        // correctly transfers the runner's compiled entry to its worker.
        const first = heavyDeclarations - declarations;
        const values = Array.from({ length: declarations }, (_, index) => first + index);
        const source = `${values.map((i) => `const value${i}: { value: number } = { value: ${i} };`).join("\n")}\nexport const heavy = value4999.value;\n`;
        writeFileSync(heavy, source);
        writeFileSync(workerHeavy, source);
      }
      const report = join(directory, "report.json");
      const childEnv: Env = {
        ...process.env,
        CI: undefined,
        ...reportIsolation,
        JEST_WORKER_ID: undefined,
        FORCE_COLOR: "0",
        NO_COLOR: undefined,
        TEST_WORKER_INDEX: undefined,
        TEST_PARALLEL_INDEX: undefined,
        GITHUB_ACTIONS: undefined,
        DISPATCH_E2E_MODULE_TIMING: "1",
        DISPATCH_E2E_MODULE_TIMING_CI: undefined,
        DISPATCH_E2E_MODULE_TIMING_HANDOFF: undefined,
        ...fixtureCI,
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
        MODULE_TIMING_OBSERVER_FAULT: undefined,
        MODULE_TIMING_SETUP_THROW: undefined,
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
        from,
      });
      writeFileSync(join(directory, "stdout.log"), run.stdout);
      writeFileSync(join(directory, "stderr.log"), run.stderr);
      retain(`${name}.stdout.log`, run.stdout);
      retain(`${name}.stderr.log`, run.stderr);
      const events = readdirSync(witnesses).flatMap((file) =>
        readFileSync(join(witnesses, file), "utf8")
          .trimEnd()
          .split("\n")
          .filter(Boolean)
          .map((line) => JSON.parse(line) as Witness)
      );
      retain(`${name}.witnesses.json`, JSON.stringify(events, null, 2));
      const enabled =
        !listsRows(args) &&
        (childEnv.GITHUB_ACTIONS === "true" || childEnv.DISPATCH_E2E_MODULE_TIMING === "1");
      let blocks: ModuleTimingBlock[] = [];
      let refusal: string | undefined;
      if (enabled) {
        try {
          blocks = readModuleTimingRecords(run.stderr);
        } catch (error) {
          refusal = String(error);
        }
      }
      retain(
        `${name}.result.json`,
        JSON.stringify(
          { group, name, code: run.code, args, early, env, refusal, sourceRoot, directory },
          null,
          2
        )
      );
      return {
        name,
        code: run.code,
        stdout: run.stdout,
        stderr: run.stderr,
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
    },
  };
}

export function block(run: FixtureRun): ModuleTimingBlock {
  const [value, ...others] = run.blocks;
  if (!value || others.length > 0)
    throw new Error(
      `Expected one complete timing block (${run.directory}): ${run.refusal ?? run.stderr}`
    );
  return value;
}
export function testSpans(run: FixtureRun): ModuleTimingRecord[] {
  return block(run).records.filter((item) => item.phase === "loadTestFile");
}
export function eventsOf<E extends ModuleTimingObservation["event"]>(
  observed: ModuleTimingBlock,
  event: E
): Extract<ModuleTimingObservation, { event: E }>[] {
  return observed.observations.filter(
    (item): item is Extract<ModuleTimingObservation, { event: E }> => item.event === event
  );
}
export function milliseconds(span: { entryNs: string; exitNs: string }): number {
  return Number(BigInt(span.exitNs) - BigInt(span.entryNs)) / 1e6;
}
/** The one record of `records` in the witness's process whose interval holds the witness's. */
export function containing(records: ModuleTimingRecord[], event: Witness): ModuleTimingRecord {
  const matches = records.filter(
    (item) =>
      item.pid === event.pid &&
      BigInt(item.entryNs) <= BigInt(event.entryNs) &&
      BigInt(item.exitNs) >= BigInt(event.exitNs)
  );
  const [match, ...others] = matches;
  if (!match || others.length > 0)
    throw new Error(`Expected one span containing ${event.name}, found ${matches.length}`);
  return match;
}
export function reportedRows(suite: ReportSuite): ({ title: string } & ReportResult)[] {
  return [
    ...(suite.specs ?? []).flatMap((spec) =>
      spec.tests.flatMap((item) => item.results.map((result) => ({ title: spec.title, ...result })))
    ),
    ...(suite.suites ?? []).flatMap(reportedRows),
  ];
}
/** The SHA-256 of each transform-cache entry that holds the heavy source's compiled output. */
export function cacheEvidence(directory: string): Record<string, string> {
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
