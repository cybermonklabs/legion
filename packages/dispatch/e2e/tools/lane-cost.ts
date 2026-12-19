/** `bun e2e/tools/lane-cost.ts --population <json> --report <report.json> [--records <dir>]
 *  [--requests <dir>] [--budget <s>] [--real-budget <s>] [--target-max <s>]
 *  [--start-budget real=<ms>,stub=<ms>] [--overhead <fraction>] [--seed-share <fraction>]
 *  [--seed-requests <n>] [--no-duplicate-seeds] [--json]`: what one browser run cost, in
 *  row-seconds by target, spec, project and stack, and which budgets it passed.
 *
 * Run it from packages/dispatch. What it reads:
 * - `--population`, the population index (`bazel build //packages/dispatch:e2e_population` writes
 *   bazel-bin/packages/dispatch/e2e_population.json): each target's label, its stack (`real` or
 *   `stub`), its projects and its spec files. The stack of a row comes from it.
 * - `--report`, a merged Playwright JSON report (`bunx playwright merge-reports --reporter=json`
 *   over the run's blob reports). A row is one test in one project (e2e/tools/row-identity.ts
 *   names it); its time is the sum of every attempt's duration but a skipped one's, as
 *   docs/testing/what-a-spec-costs-the-browser-lane.md counts it.
 * - `--records <dir>`, the run's target outputs: anywhere beneath `<dir>`, a
 *   `testlogs/<package>/<target>/` holding `test.xml` or `test.outputs/` is that target's record,
 *   and the `bep.json` beside `testlogs/` is its Build Event Protocol file. That is the layout of
 *   CI's `bazel-bep-test-browser-<leg>` artifacts (`<artifact>/ordinary/`) and of
 *   `browser-job.sh --out`. Each record's blob reports (`test.outputs/blob-report/*.zip`) place each
 *   row in the target that ran it; without records a row goes to the population target whose specs
 *   and projects hold it. With `--population`, each population target that left no record is
 *   named and the tool exits 2. With `--report`, a row of the records' blob reports that the
 *   report lacks is named and the tool exits 2: such a report was merged from fewer blob reports
 *   than the run left, and its row-seconds are too low.
 * - `--requests <dir>`, the same kind of directory, whose records give each row's server requests:
 *   the Dispatch server's request log of the worker that ran the row
 *   (`test.outputs/dispatch-e2e-record/workers/worker-<parallelIndex>/dispatch.log`), joined to the
 *   row by its parallel index and its time window. This is the port of BrowserRows' `prof.py` (the
 *   requests a row's worker served while it ran) and `setup.py` (the seed phase, the seed calls and
 *   the duplicate seed groups), kept in e2e/tools/reference/.
 * Without `--report`, the rows are read from the records' blob reports, so a command that names
 * only `--records` or `--requests` counts the same rows. Without `--population`, the stack is
 * UNKNOWN and the budgets that need it refuse to run.
 *
 * What it prints: the row-seconds and the rows that ran, then by stack, project, target and spec
 * each one's row-seconds, share and rows, the costliest first. With records, each target's run
 * time from the last attempt its BEP file holds (the attempt whose outputs the record keeps), how
 * long after that attempt's start its first row started, and its time outside rows (its run time
 * less the time at least one of its rows ran), and their sum against the row-seconds; a target
 * whose result a cache served (`cachedLocally`, or `executionInfo.cachedRemotely`) has no timing
 * of this run's, so each is UNKNOWN. With `--requests`, over every attempt that was not skipped,
 * however short (`setup.py` read only those of 500 ms or more): its seed phase (from the end of
 * its Before Hooks to its first Navigate or Reload), its seed calls (the requests its own Node
 * process sent from its start to that page, counted by route, but the harness's own hooks, its
 * block's first seed in its worker and its block restore steps, whose calls are the block's
 * restore cost and stay in its seed phase), the requests its worker served
 * while it ran; and the duplicate seed groups: rows of one spec and project with the same seed
 * calls and the same first page, ids in the address read as `:id`, each row counted once however
 * many attempts it made. A stubbed target has no server, so its rows' seed calls are none; a
 * real-stack row whose server log the records lack is UNKNOWN, named, and in no group.
 *
 * The budgets, each named with its figure when the run passes it:
 *   --budget <s>          the row-seconds of every row
 *   --real-budget <s>     the row-seconds of the rows of projects `chromium` and `iphone` of
 *                         real-stack targets
 *   --target-max <s>      the run time of the longest attempt of any target
 *   --start-budget real=<ms>,stub=<ms>
 *                         each target's time from its start to its first row's start, by stack
 *   --overhead <fraction> the time outside rows of every target, over the row-seconds
 *   --seed-share <fraction>
 *                         the seed phase of every row, over the row-seconds
 *   --seed-requests <n>   the seed calls of the row that sends the most
 *   --no-duplicate-seeds  any duplicate seed group
 * `--json` prints the same figures as one JSON document on stdout, and each row's row-seconds
 * (`byRow`) and each seed attempt's calls and first page (`seed.attempts`) besides.
 *
 * Exit status: 0 when every budget named is met; 1 when the run passes one; 2 for a usage error,
 * an input it cannot read, a population target that left no record, a report that lacks rows the
 * records' blob reports hold, a run in which no row ran, or a budget whose figure is UNKNOWN
 * because an input the figure needs is missing or came from a cache. A figure that
 * counted nothing because nothing was read prints UNKNOWN and what could not be read, never 0.
 */
import { existsSync, readdirSync, readFileSync, realpathSync, statSync } from "node:fs";
import { basename, dirname, join, relative } from "node:path";
import { parseArgs } from "node:util";
import { inflateRawSync } from "node:zlib";

import { type Bep, epochMs, readBep } from "./bep";
import { type PopulationTarget, readPopulation } from "./population-index";
import { caseOf, type ReportRow, reportRows, rowIdentity, specPath } from "./row-identity";

const usage = [
  "usage: bun e2e/tools/lane-cost.ts --population <json> --report <report.json> [--records <dir>]",
  "         [--requests <dir>] [--budget <s>] [--real-budget <s>] [--target-max <s>]",
  "         [--start-budget real=<ms>,stub=<ms>] [--overhead <fraction>] [--seed-share <fraction>]",
  "         [--seed-requests <n>] [--no-duplicate-seeds] [--json]",
  "  --population          the population index (e2e_population.json): each target's stack, projects",
  "                        and specs",
  "  --report              a merged Playwright JSON report; without it the rows come from the",
  "                        records' blob reports",
  "  --records             a run's target outputs (testlogs/<package>/<target>/ beside bep.json); a",
  "                        population target that left none exits 2",
  "  --requests            a run's target outputs whose server logs give each row's requests",
  "  --budget              at most this many row-seconds",
  "  --real-budget         at most this many row-seconds in the chromium and iphone rows of",
  "                        real-stack targets",
  "  --target-max          no target runs longer than this many seconds",
  "  --start-budget        each target's first row at most this many ms after its start, by stack",
  "  --overhead            time outside rows at most this fraction of the row-seconds",
  "  --seed-share          the seed phase at most this fraction of the row-seconds",
  "  --seed-requests       no row sends more than this many requests before its first page",
  "  --no-duplicate-seeds  no two rows of one spec and project share their seed calls and first page",
  "  --json                the figures as one JSON document",
].join("\n");

/** The steps of `blockStates` (e2e/reset.ts): every step it takes starts with the first; the step
 *  that seeds a block's state with the second, and the step that restores it in place for a row
 *  with the third, each followed by the block's name and parameter hash. */
const BLOCK_STATE_STEP = "blockState ";
const BLOCK_SEED_STEP = "blockState seed ";
const BLOCK_RESTORE_STEP = "blockState restore ";

/** The test hooks the harness's own reset and block restores call on the server, by method and
 *  route: no seed of the row's, so no seed call. A product route a row calls is a seed call wherever
 *  the row calls it from, but inside its block's restore step (`BLOCK_RESTORE_STEP`): what that step
 *  writes is what the restored tables do not carry, the fakes and the agent-stream replay the
 *  restore's quiesce clears, so it is the block's restore and each row of the block writes it
 *  again. Its time stays in the row's seed phase. */
const HARNESS_HOOKS: Readonly<Record<string, true>> = {
  "POST /api/v1/artifacts/_test/quiesce": true,
  "POST /api/v1/database/_test/forget": true,
};

/** The projects `--real-budget` counts. */
const REAL_BUDGET_PROJECTS: readonly string[] = ["chromium", "iphone"];

/** `setup.py`'s ids in a first page's address: a UUID, an issue key, a number. */
const ADDRESS_ID =
  /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[A-Z]{2,6}-\d+\b|\b\d+\b/gu;

/** `prof.py`'s request line of the Dispatch server's log. */
const REQUEST_LINE =
  /^time=(\S+) level=\S+ msg="dispatch: request" method=(\S+) route=(\S+) .*? status=(\d+) elapsed_ms=(\d+)(?: bytes=\d+)?(?: db_ms=(\d+))?/u;

type Stack = "real" | "stub";

/** One attempt of a row, from the report or a blob report. */
interface Attempt {
  readonly identity: string;
  readonly spec: string;
  readonly project: string;
  readonly retry: number;
  readonly status: string;
  readonly durationMs: number;
  /** -1 where the source gave no start. */
  readonly startMs: number;
}

/** A target's record: its directory and the BEP file of its run. */
interface TargetRecord {
  readonly label: string;
  readonly dir: string;
  readonly bep: string;
}

/** An attempt as its target's blob report gives it, with what the seed measures read of its steps:
 *  the end of its Before Hooks (its start when it had none), its first Navigate or Reload that
 *  started at or after that end, the steps in which it seeded a block's state (`blockState seed
 *  <name> <hash>`, e2e/reset.ts) and those in which it took a copy of one (`blockState restore
 *  <name> <hash>`), and whether it took a block's state at all. */
interface BlobAttempt extends Attempt {
  readonly record: TargetRecord;
  readonly parallelIndex: number;
  /** The worker process: a worker that restarts after a failure is another one. */
  readonly workerIndex: number;
  readonly hooksEndMs: number;
  readonly nav: { readonly startMs: number; readonly address: string } | undefined;
  readonly blockSeeds: readonly BlockStep[];
  readonly blockRestores: readonly BlockStep[];
  readonly blockState: boolean;
}

/** One `blockState seed` or `blockState restore` step: its block's name and hash, and its time. */
interface BlockStep {
  readonly block: string;
  readonly startMs: number;
  durationMs: number;
}

/** An attempt and the target it ran in: the one its blob report names, or the one population
 *  target whose specs and projects hold it. `candidates` are the targets it could be in. */
interface Placed {
  readonly attempt: Attempt;
  readonly target: string | undefined;
  readonly candidates: readonly string[];
}

/** A row that ran, placed in its target, and its time. */
interface Row {
  readonly target: string | undefined;
  readonly stack: Stack | undefined;
  readonly identity: string;
  readonly spec: string;
  readonly project: string;
  readonly ms: number;
}

/** The rows of one stack, project, target or spec. */
interface Group {
  readonly key: string;
  readonly ms: number;
  readonly rows: readonly Row[];
}

/** One request line of a worker's server log. */
interface Request {
  readonly whenMs: number;
  readonly method: string;
  readonly route: string;
  readonly status: number;
  readonly elapsedMs: number;
  readonly dbMs: number;
  readonly node: boolean;
}

/** The requests a worker served while a row ran (WebSocket upgrades left out), and those of them
 *  the row's own Node process sent. */
interface Served {
  count: number;
  ms: number;
  dbMs: number;
  nodeCount: number;
  nodeMs: number;
}

/** What the seed measures read of one attempt: its first page's address with its ids read as
 *  `:id` (empty when it opened none), its seed calls, the calls of its block restore steps before
 *  that page, and the requests its worker served, which are undefined where the worker's server
 *  log is not in the records; `stub` marks a stubbed target, which has no server. */
interface SeedRow {
  readonly attempt: BlobAttempt;
  readonly seedPhaseMs: number;
  readonly firstPage: string;
  readonly seed: ReadonlyMap<string, number> | undefined;
  readonly restoreCalls: number | undefined;
  readonly served: Served | undefined;
  readonly stub: boolean;
}

/** Rows of one spec and project with the same seed calls and the same first page, one attempt of
 *  each row: a retried row's attempts are one row. */
interface SeedGroup {
  readonly spec: string;
  readonly project: string;
  readonly seed: ReadonlyMap<string, number>;
  readonly firstPage: string;
  readonly rows: SeedRow[];
}

/** A block seeded more than once in one target and project: its seeds after the first. */
interface BlockSeedRepeat {
  readonly target: string;
  readonly project: string;
  readonly block: string;
  readonly seeds: number;
}

/** The seed measures: `rows` and `known` hold attempts (a retried row has one for each), and every
 *  count the tool prints of them counts rows. */
interface SeedFigures {
  readonly rows: readonly SeedRow[];
  readonly known: readonly SeedRow[];
  readonly phaseMs: number;
  /** Attempts that were not skipped which the report holds and no blob report does: no steps, so
   *  no seed phase. */
  readonly phaseUnknown: number;
  readonly duplicates: readonly SeedGroup[];
  /** The rows in a duplicate seed group. */
  readonly duplicateRows: number;
  /** The blocks each seeded once in each target and project, by their seed steps. */
  readonly blockSeeds: number;
  readonly repeatedBlocks: readonly BlockSeedRepeat[];
  /** The calls the rows' block restore steps sent before their first pages, none of them a row's
   *  seed call, and the rows that sent one. */
  readonly restoreCalls: number;
  readonly restoreRows: number;
}

/** A target's time from its record. Undefined parts are not known. */
interface Timing {
  readonly label: string;
  readonly stack: Stack | undefined;
  /** The last attempt's, whose outputs the record keeps. */
  readonly durationMs: number | undefined;
  readonly firstRowMs: number | undefined;
  readonly outsideMs: number | undefined;
  /** Every attempt this run made of the target, the last one included; none for a target whose
   *  result came from a cache. */
  readonly attempts: readonly BepAttempt[];
}

/** One attempt of a target in a BEP file. `cached` where a cache served it (`cachedLocally`, or
 *  `executionInfo.cachedRemotely`: Bazel 8.9.0 gives a disk cache hit this run's start and the
 *  stored run's duration, and its outputs are the stored run's). */
interface BepAttempt {
  readonly attempt: number;
  readonly startMs: number;
  readonly durationMs: number;
  readonly cached: boolean;
}

interface Budget {
  readonly flag: string;
  readonly limit: string;
  readonly verdict: "met" | "passed" | "unknown";
  readonly lines: readonly string[];
}

/** Everything the tool prints. */
interface Figures {
  readonly rows: readonly Row[];
  readonly totalMs: number;
  readonly byStack: readonly Group[];
  readonly byProject: readonly Group[];
  readonly byTarget: readonly Group[];
  readonly bySpec: readonly Group[];
  readonly stackOf: (label: string | undefined) => Stack | undefined;
  readonly timing: readonly Timing[] | undefined;
  readonly seed: SeedFigures | undefined;
  /** Rows of the records' blob reports that the report lacks. */
  readonly missingRows: number;
  /** Targets whose record holds no blob report, so their rows are not known. */
  readonly blobless: readonly string[];
}

/** Where the tool's lines go: stdout and stderr, or a test's lists. */
export interface Output {
  readonly out: (line: string) => void;
  readonly err: (line: string) => void;
}

const hostOutput: Output = { err: (line) => console.error(line), out: (line) => console.log(line) };

/** What ends the tool with exit 2: an input it cannot read, or a usage error (`usage` set). */
class Stop extends Error {
  constructor(
    message: string,
    readonly usage = false
  ) {
    super(message);
  }
}

/** The lines for stderr, and whether an input a figure needs was missing, which exits 2. */
class Findings {
  readonly lines: string[] = [];
  incomplete = false;

  note(line: string, incomplete = false): void {
    this.lines.push(line);
    if (incomplete) this.incomplete = true;
  }
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function isDirectory(path: string): boolean {
  return existsSync(path) && statSync(path).isDirectory();
}

const plural = (count: number, word: string): string =>
  `${count.toLocaleString("en-US")} ${count === 1 ? word : `${word}s`}`;
const seconds = (ms: number): string =>
  (ms / 1000).toLocaleString("en-US", { maximumFractionDigits: 1, minimumFractionDigits: 1 });
const percent = (share: number): string => `${(share * 100).toFixed(1)}%`;
const sum = (values: readonly number[]): number =>
  values.reduce((total, value) => total + value, 0);

/** Every target record beneath `root`. */
export function scanRecords(root: string): TargetRecord[] {
  if (!isDirectory(root)) throw new Stop(`cannot read the records ${root}: it is no directory`);
  const found: TargetRecord[] = [];
  const collect = (testlogs: string, dir: string): void => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (!entry.isDirectory()) continue;
      const path = join(dir, entry.name);
      if (existsSync(join(path, "test.xml")) || existsSync(join(path, "test.outputs"))) {
        const name = relative(testlogs, path);
        found.push({
          bep: join(dirname(testlogs), "bep.json"),
          dir: path,
          label: `//${dirname(name)}:${basename(name)}`,
        });
      } else {
        collect(testlogs, path);
      }
    }
  };
  const walk = (dir: string): void => {
    if (basename(dir) === "testlogs") {
      collect(dir, dir);
      return;
    }
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (entry.isDirectory()) walk(join(dir, entry.name));
    }
  };
  walk(root);
  return found;
}

/** The text of entry `name` of the zip at `path`, stored or deflated (PKWARE's APPNOTE.TXT). */
export function zipEntry(path: string, name: string): string {
  const zip = readFileSync(path);
  const refuse = (why: string): Stop => new Stop(`${path} is no zip: ${why}`);
  // The end record closes the file, unless a comment of at most 65,535 bytes follows it.
  let end = -1;
  for (let at = zip.length - 22; at >= Math.max(0, zip.length - 22 - 0xffff); at--) {
    if (zip.readUInt32LE(at) === 0x06054b50) {
      end = at;
      break;
    }
  }
  if (end < 0) throw refuse("it has no end of central directory record");
  const count = zip.readUInt16LE(end + 10);
  let at = zip.readUInt32LE(end + 16);
  if (count === 0xffff || at === 0xffffffff) {
    throw refuse("it is a zip64 archive, which this reader does not read");
  }
  for (let index = 0; index < count; index++) {
    if (at + 46 > zip.length || zip.readUInt32LE(at) !== 0x02014b50) {
      throw refuse(`its central directory entry ${index} is cut short or malformed`);
    }
    const method = zip.readUInt16LE(at + 10);
    const packedSize = zip.readUInt32LE(at + 20);
    const nameLength = zip.readUInt16LE(at + 28);
    const local = zip.readUInt32LE(at + 42);
    if (zip.toString("utf8", at + 46, at + 46 + nameLength) === name) {
      if (local + 30 > zip.length || zip.readUInt32LE(local) !== 0x04034b50) {
        throw refuse(`the local header of ${name} is malformed`);
      }
      const start = local + 30 + zip.readUInt16LE(local + 26) + zip.readUInt16LE(local + 28);
      const packed = zip.subarray(start, start + packedSize);
      if (method === 0) return packed.toString("utf8");
      if (method !== 8) {
        throw refuse(
          `${name} is compressed with method ${method}, which this reader does not read`
        );
      }
      try {
        return inflateRawSync(packed).toString("utf8");
      } catch (error) {
        throw refuse(`${name} does not inflate: ${messageOf(error)}`);
      }
    }
    at += 46 + nameLength + zip.readUInt16LE(at + 30) + zip.readUInt16LE(at + 32);
  }
  throw new Stop(`${path} holds no ${name}`);
}

/** Playwright's blob events, in the fields this reads; each one optional, so a field another
 *  version leaves out is never read as a value. */
interface BlobEvent {
  readonly method?: string;
  readonly params?: {
    readonly config?: { readonly rootDir?: string };
    readonly project?: { readonly name?: string; readonly suites?: readonly BlobEntry[] };
    readonly testId?: string;
    readonly resultId?: string;
    readonly result?: {
      readonly id?: string;
      readonly retry?: number;
      readonly parallelIndex?: number;
      readonly workerIndex?: number;
      readonly startTime?: number;
      readonly duration?: number;
      readonly status?: string;
    };
    readonly step?: {
      readonly id?: string;
      readonly parentStepId?: string;
      readonly title?: string;
      readonly subtitle?: string;
      readonly startTime?: number;
      readonly duration?: number;
    };
  };
}

/** A suite (it has `entries`) or a test (it has `testId`) of a blob's `onProject`. */
interface BlobEntry {
  readonly title?: string;
  readonly testId?: string;
  readonly location?: { readonly file?: string };
  readonly annotations?: readonly { readonly type: string; readonly description?: string }[];
  readonly entries?: readonly BlobEntry[];
}

/** The attempts of the blob report at `path`, which `record`'s target wrote. */
function readBlob(path: string, record: TargetRecord): BlobAttempt[] {
  let rootDir: string | undefined;
  const tests = new Map<string, { identity: string; spec: string; project: string }>();
  const begins = new Map<
    string,
    { testId: string; retry: number; parallelIndex: number; workerIndex: number; startMs: number }
  >();
  const hooks = new Map<string, { resultId: string; startMs: number; durationMs: number }>();
  const navs = new Map<string, { startMs: number; address: string }[]>();
  const blockSteps = new Map<string, BlockStep>();
  const blockSeeds = new Map<string, BlockStep[]>();
  const blockRestores = new Map<string, BlockStep[]>();
  const blockStates = new Set<string>();
  const ends: { resultId: string; durationMs: number; status: string }[] = [];
  const project = (
    name: string,
    entries: readonly BlobEntry[],
    titles: readonly string[]
  ): void => {
    for (const entry of entries) {
      if (entry.entries) {
        // A describe with no title adds nothing to a row's titles, as in row-identity.ts.
        project(name, entry.entries, entry.title ? [...titles, entry.title] : titles);
      } else if (entry.testId !== undefined) {
        if (rootDir === undefined) {
          throw new Stop(`${path}: a project comes before the config that names its rootDir`);
        }
        const spec = specPath(rootDir, entry.location?.file ?? "");
        const titlePath = [...titles, entry.title ?? ""];
        const identity = rowIdentity({
          case: caseOf(entry.annotations),
          project: name,
          spec,
          titlePath,
        });
        tests.set(entry.testId, { identity, project: name, spec });
      }
    }
  };
  zipEntry(path, "report.jsonl")
    .split("\n")
    .forEach((line, index) => {
      if (line === "") return;
      let event: BlobEvent;
      try {
        // The blob reporter's own format; each field read is checked where it is used.
        event = JSON.parse(line) as BlobEvent;
      } catch {
        throw new Stop(`${path}: line ${index + 1} of report.jsonl is no JSON`);
      }
      const params = event.params;
      switch (event.method) {
        case "onConfigure":
          rootDir = params?.config?.rootDir;
          break;
        case "onProject":
          // A file suite's title is its path, not a describe title.
          for (const file of params?.project?.suites ?? []) {
            project(params?.project?.name ?? "", file.entries ?? [], []);
          }
          break;
        case "onTestBegin": {
          const result = params?.result;
          if (
            params?.testId === undefined ||
            result?.id === undefined ||
            typeof result.startTime !== "number"
          ) {
            throw new Stop(
              `${path}: line ${index + 1} begins an attempt with no test, id or start`
            );
          }
          begins.set(result.id, {
            parallelIndex: result.parallelIndex ?? -1,
            retry: result.retry ?? 0,
            startMs: result.startTime,
            testId: params.testId,
            workerIndex: result.workerIndex ?? -1,
          });
          break;
        }
        case "onStepBegin": {
          const step = params?.step;
          if (
            params?.resultId === undefined ||
            step?.id === undefined ||
            typeof step.startTime !== "number"
          )
            break;
          if (step.title === "Before Hooks" && step.parentStepId === undefined) {
            hooks.set(step.id, {
              durationMs: 0,
              resultId: params.resultId,
              startMs: step.startTime,
            });
          } else if (step.title === "Navigate" || step.title === "Reload") {
            const list = navs.get(params.resultId) ?? [];
            navs.set(params.resultId, list);
            list.push({ address: step.subtitle ?? "", startMs: step.startTime });
          } else if (step.title?.startsWith(BLOCK_STATE_STEP)) {
            blockStates.add(params.resultId);
            const title = step.title;
            const kind = [BLOCK_SEED_STEP, BLOCK_RESTORE_STEP].find((prefix) =>
              title.startsWith(prefix)
            );
            if (kind !== undefined) {
              const block = {
                block: title.slice(kind.length),
                durationMs: 0,
                startMs: step.startTime,
              };
              blockSteps.set(step.id, block);
              const byResult = kind === BLOCK_SEED_STEP ? blockSeeds : blockRestores;
              const list = byResult.get(params.resultId) ?? [];
              byResult.set(params.resultId, list);
              list.push(block);
            }
          }
          break;
        }
        case "onStepEnd": {
          const id = params?.step?.id;
          const hook = id === undefined ? undefined : hooks.get(id);
          if (hook) hook.durationMs = params?.step?.duration ?? 0;
          const block = id === undefined ? undefined : blockSteps.get(id);
          if (block) block.durationMs = params?.step?.duration ?? 0;
          break;
        }
        case "onTestEnd": {
          const result = params?.result;
          if (
            result?.id === undefined ||
            typeof result.duration !== "number" ||
            result.status === undefined
          ) {
            throw new Stop(
              `${path}: line ${index + 1} ends an attempt with no id, duration or status`
            );
          }
          ends.push({ durationMs: result.duration, resultId: result.id, status: result.status });
          break;
        }
      }
    });
  const hooksEnd = new Map<string, number>();
  for (const hook of hooks.values()) {
    const end = hook.startMs + hook.durationMs;
    hooksEnd.set(hook.resultId, Math.max(hooksEnd.get(hook.resultId) ?? end, end));
  }
  return ends.map((end) => {
    const begin = begins.get(end.resultId);
    const test = begin === undefined ? undefined : tests.get(begin.testId);
    if (begin === undefined || test === undefined) {
      throw new Stop(`${path}: attempt ${end.resultId} ends with no begin or no test of a project`);
    }
    const hooksEndMs = hooksEnd.get(end.resultId) ?? begin.startMs;
    // The earliest at or after the hooks' end; of two at one time, the one that began first.
    let nav: BlobAttempt["nav"];
    for (const candidate of navs.get(end.resultId) ?? []) {
      if (
        candidate.startMs >= hooksEndMs &&
        (nav === undefined || candidate.startMs < nav.startMs)
      ) {
        nav = candidate;
      }
    }
    return {
      blockRestores: blockRestores.get(end.resultId) ?? [],
      blockSeeds: blockSeeds.get(end.resultId) ?? [],
      blockState: blockStates.has(end.resultId),
      durationMs: end.durationMs,
      hooksEndMs,
      identity: test.identity,
      nav,
      parallelIndex: begin.parallelIndex,
      project: test.project,
      record,
      retry: begin.retry,
      spec: test.spec,
      startMs: begin.startMs,
      status: end.status,
      workerIndex: begin.workerIndex,
    };
  });
}

/** Every attempt of the merged report at `path`. */
function reportAttempts(path: string): Attempt[] {
  let rows: readonly ReportRow[];
  try {
    rows = reportRows(JSON.parse(readFileSync(path, "utf8")));
  } catch (error) {
    throw new Stop(`cannot read the report ${path}: ${messageOf(error)}`);
  }
  return rows.flatMap((row) =>
    row.results.map((result) => {
      if (result.status !== "skipped" && result.duration < 0) {
        throw new Stop(`the report ${path} gives an attempt of "${row.identity}" no duration`);
      }
      const startMs = epochMs(result.startTime);
      return {
        durationMs: Math.max(result.duration, 0),
        identity: row.identity,
        project: row.parts.project,
        retry: result.retry,
        spec: row.parts.spec,
        startMs: Number.isNaN(startMs) ? -1 : startMs,
        status: result.status,
      };
    })
  );
}

/** What one attempt is known by in the report and in its blob report alike. The merge renumbers
 *  each worker, so the worker is no part of it. */
const attemptKey = (attempt: Attempt): string =>
  `${attempt.identity}\u0000${attempt.retry}\u0000${attempt.startMs}`;

/** A worker's server log: its request lines by time, or why there are none, the file missing or
 *  holding no request line. */
type ServerLog = Request[] | "missing" | "empty";

function serverLog(path: string): ServerLog {
  if (!existsSync(path)) return "missing";
  const requests: Request[] = [];
  for (const line of readFileSync(path, "utf8").split("\n")) {
    const match = REQUEST_LINE.exec(line);
    if (!match) continue;
    requests.push({
      dbMs: Number(match[6] ?? 0),
      elapsedMs: Number(match[5]),
      node: line.includes("user_agent=node "),
      method: match[2] ?? "",
      route: match[3] ?? "",
      status: Number(match[4]),
      whenMs: epochMs(match[1] ?? ""),
    });
  }
  if (requests.length === 0) return "empty";
  return requests.sort((a, b) => a.whenMs - b.whenMs);
}

/** The first index of `requests` at or after `ms`. */
function firstAt(requests: readonly Request[], ms: number): number {
  let low = 0;
  let high = requests.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if ((requests[middle]?.whenMs ?? Infinity) < ms) low = middle + 1;
    else high = middle;
  }
  return low;
}

/** Each label's timed attempts in the BEP file at `path`, in attempt order. */
function bepAttempts(path: string): Map<string, BepAttempt[]> {
  const attempts = new Map<string, BepAttempt[]>();
  if (!existsSync(path)) return attempts;
  let bep: Bep;
  try {
    bep = readBep(readFileSync(path, "utf8"), path);
  } catch (error) {
    throw new Stop(messageOf(error));
  }
  for (const { attempt, cached, durationMs, label, startMs } of bep.attempts) {
    if (!Number.isFinite(startMs) || !Number.isFinite(durationMs)) continue;
    attempts.set(
      label,
      [...(attempts.get(label) ?? []), { attempt, cached, durationMs, startMs }].sort(
        (a, b) => a.attempt - b.attempt
      )
    );
  }
  return attempts;
}

/** The milliseconds at least one of `attempts` ran. */
function coveredMs(attempts: readonly Attempt[]): number {
  const spans = attempts
    .map((attempt) => [attempt.startMs, attempt.startMs + attempt.durationMs] as const)
    .sort((a, b) => a[0] - b[0]);
  let covered = 0;
  let open = spans[0]?.[0] ?? 0;
  let close = open;
  for (const [start, end] of spans) {
    if (start > close) {
      covered += close - open;
      open = start;
      close = end;
    } else {
      close = Math.max(close, end);
    }
  }
  return covered + close - open;
}

interface Options {
  readonly population?: string;
  readonly report?: string;
  readonly records?: string;
  readonly requests?: string;
  readonly budget?: number;
  readonly realBudget?: number;
  readonly targetMax?: number;
  readonly startBudget?: Readonly<Record<Stack, number>>;
  readonly overhead?: number;
  readonly seedShare?: number;
  readonly seedRequests?: number;
  readonly noDuplicateSeeds: boolean;
  readonly json: boolean;
  /** Each value flag as the command line spelled it, for the budget lines. */
  readonly spelled: Readonly<Record<string, string>>;
}

function readOptions(args: readonly string[]): Options {
  let values: Record<string, string | boolean | undefined>;
  try {
    ({ values } = parseArgs({
      args: [...args],
      options: {
        budget: { type: "string" },
        json: { type: "boolean" },
        "no-duplicate-seeds": { type: "boolean" },
        overhead: { type: "string" },
        population: { type: "string" },
        "real-budget": { type: "string" },
        records: { type: "string" },
        report: { type: "string" },
        requests: { type: "string" },
        "seed-requests": { type: "string" },
        "seed-share": { type: "string" },
        "start-budget": { type: "string" },
        "target-max": { type: "string" },
      },
      strict: true,
    }));
  } catch (error) {
    throw new Stop(messageOf(error), true);
  }
  const spelled = Object.fromEntries(
    Object.entries(values).filter(
      (entry): entry is [string, string] => typeof entry[1] === "string"
    )
  );
  const amount = (name: string, whole = false): number | undefined => {
    const value = spelled[name];
    if (value === undefined) return undefined;
    const number = Number(value);
    if (
      value.trim() === "" ||
      !Number.isFinite(number) ||
      number < 0 ||
      (whole && !Number.isInteger(number))
    ) {
      throw new Stop(`--${name} takes a number of at least 0, not ${JSON.stringify(value)}`, true);
    }
    return number;
  };
  let startBudget: Options["startBudget"];
  const start = spelled["start-budget"];
  if (start !== undefined) {
    const match = /^real=(\d+),stub=(\d+)$|^stub=(\d+),real=(\d+)$/u.exec(start);
    if (!match)
      throw new Stop(
        `--start-budget takes real=<ms>,stub=<ms>, not ${JSON.stringify(start)}`,
        true
      );
    startBudget = { real: Number(match[1] ?? match[4]), stub: Number(match[2] ?? match[3]) };
  }
  const options: Options = {
    budget: amount("budget"),
    json: values.json === true,
    noDuplicateSeeds: values["no-duplicate-seeds"] === true,
    overhead: amount("overhead"),
    population: spelled.population,
    realBudget: amount("real-budget"),
    records: spelled.records,
    report: spelled.report,
    requests: spelled.requests,
    seedRequests: amount("seed-requests", true),
    seedShare: amount("seed-share"),
    spelled,
    startBudget,
    targetMax: amount("target-max"),
  };
  if (
    options.report === undefined &&
    options.records === undefined &&
    options.requests === undefined
  ) {
    throw new Stop("one of --report, --records and --requests names the rows", true);
  }
  const population = "--population, which gives each target's stack";
  const records = "--records, whose BEP files give each target's start and run time";
  const requests = "--requests, whose records give each row's steps and server log";
  const haveRecords = options.records !== undefined || options.requests !== undefined;
  const needs: [flag: string, named: boolean, met: boolean, what: string][] = [
    [
      "--real-budget",
      options.realBudget !== undefined,
      options.population !== undefined,
      population,
    ],
    [
      "--start-budget",
      options.startBudget !== undefined,
      options.population !== undefined,
      population,
    ],
    ["--target-max", options.targetMax !== undefined, haveRecords, records],
    ["--start-budget", options.startBudget !== undefined, haveRecords, records],
    ["--overhead", options.overhead !== undefined, haveRecords, records],
    ["--seed-share", options.seedShare !== undefined, options.requests !== undefined, requests],
    [
      "--seed-requests",
      options.seedRequests !== undefined,
      options.requests !== undefined,
      requests,
    ],
    ["--no-duplicate-seeds", options.noDuplicateSeeds, options.requests !== undefined, requests],
  ];
  for (const [flag, named, met, what] of needs) {
    if (named && !met) throw new Stop(`${flag} needs ${what}`, true);
  }
  return options;
}

/** Runs the tool with `args`, printing through `output`, and returns its exit status. */
export function laneCost(args: readonly string[], output: Output = hostOutput): number {
  try {
    return measure(readOptions(args), output);
  } catch (error) {
    if (!(error instanceof Stop)) throw error;
    output.err(error.message);
    if (error.usage) output.err(usage);
    return 2;
  }
}

/** The records beneath the directories `--records` and `--requests` name, each target once: one
 *  directory named by both is read once, and a target with two records is refused. */
function readRecords(
  options: Options,
  population: readonly PopulationTarget[] | undefined,
  findings: Findings
): Map<string, TargetRecord> {
  const records = new Map<string, TargetRecord>();
  const roots = [...new Set([options.records, options.requests])].filter(
    (root) => root !== undefined
  );
  for (const root of roots) {
    for (const record of scanRecords(root)) {
      const known = records.get(record.label);
      if (known !== undefined && realpathSync(known.dir) !== realpathSync(record.dir)) {
        throw new Stop(
          `two records of ${record.label}: ${known.dir} and ${record.dir}; name the directory of one run`
        );
      }
      records.set(record.label, record);
    }
  }
  if (roots.length > 0 && records.size === 0) {
    findings.note(`UNKNOWN: ${roots.join(" and ")} hold no record of a target`, true);
  }
  if (options.records !== undefined) {
    if (population === undefined) {
      findings.note(
        `no --population: which targets owe a record under ${options.records} is not known`
      );
    } else {
      for (const target of population) {
        if (!records.has(target.label))
          findings.note(`${target.label} left no record under ${options.records}`, true);
      }
    }
  }
  return records;
}

/** Each attempt of the run, placed in its target: the report's by the blob report that holds it,
 *  or by the population without records; the blob reports' own without a report. `missing` counts
 *  the rows of the records' blob reports that the report lacks: a report merged from fewer blob
 *  reports than the run left, whose row-seconds are too low, so the figures read from it are not
 *  the run's. */
function placeAttempts(
  options: Options,
  population: readonly PopulationTarget[] | undefined,
  haveRecords: boolean,
  blobAttempts: readonly BlobAttempt[],
  findings: Findings
): { placed: Placed[]; missing: number } {
  const quoted = (identities: Iterable<string>): string =>
    [...identities]
      .sort()
      .map((identity) => JSON.stringify(identity))
      .join(", ");
  if (options.report === undefined) {
    return {
      missing: 0,
      placed: blobAttempts.map((attempt) => ({
        attempt,
        candidates: [attempt.record.label],
        target: attempt.record.label,
      })),
    };
  }
  const attempts = reportAttempts(options.report);
  if (haveRecords) {
    const index = new Map(blobAttempts.map((attempt) => [attemptKey(attempt), attempt]));
    const unmatched = new Set<string>();
    const placed = attempts.map((attempt) => {
      const blob = index.get(attemptKey(attempt));
      if (blob === undefined) unmatched.add(attempt.identity);
      index.delete(attemptKey(attempt));
      return { attempt, candidates: blob ? [blob.record.label] : [], target: blob?.record.label };
    });
    if (unmatched.size > 0) {
      findings.note(
        `${plural(unmatched.size, "row")} of the report match no attempt of a blob report in the records: ${quoted(unmatched)}`
      );
    }
    const left = new Set([...index.values()].map((attempt) => attempt.identity));
    if (left.size > 0) {
      findings.note(
        `UNKNOWN: ${plural(left.size, "row")} of the records' blob reports ${left.size === 1 ? "is" : "are"} in no row of the report, so the report holds less than the run ran: ${quoted(left)}`,
        true
      );
    }
    return { missing: left.size, placed };
  }
  const holders = new Map<string, string[]>();
  for (const target of population ?? []) {
    for (const spec of target.specs) {
      for (const project of target.projects) {
        const key = `${spec}\u0000${project}`;
        holders.set(key, [...(holders.get(key) ?? []), target.label]);
      }
    }
  }
  const placed = attempts.map((attempt) => {
    const candidates = holders.get(`${attempt.spec}\u0000${attempt.project}`) ?? [];
    return { attempt, candidates, target: candidates.length === 1 ? candidates[0] : undefined };
  });
  if (population !== undefined) {
    const misplaced = new Map<string, { rows: Set<string>; candidates: readonly string[] }>();
    for (const { attempt, candidates } of placed) {
      if (candidates.length === 1) continue;
      const key = `${attempt.spec} [${attempt.project}]`;
      const entry = misplaced.get(key) ?? { candidates, rows: new Set<string>() };
      misplaced.set(key, entry);
      entry.rows.add(attempt.identity);
    }
    for (const [key, { rows, candidates }] of [...misplaced].sort(([a], [b]) =>
      a.localeCompare(b)
    )) {
      const one = rows.size === 1;
      findings.note(
        candidates.length === 0
          ? `${plural(rows.size, "row")} of ${key} ${one ? "matches" : "match"} no target of the population`
          : `${plural(rows.size, "row")} of ${key} ${one ? "matches" : "match"} more than one target of the population ` +
              `(${candidates.join(", ")}), so ${one ? "its" : "their"} target is not known without --records`
      );
    }
  }
  return { missing: 0, placed };
}

/** Names each row the population does not place, and each population target with no result. */
function checkPopulation(
  population: readonly PopulationTarget[] | undefined,
  placed: readonly Placed[],
  haveRecords: boolean,
  findings: Findings
): void {
  if (population === undefined) {
    findings.note(
      haveRecords
        ? "no --population: each target's stack, and which targets owe a result, are not known"
        : "no --population: each row's stack and target, and which targets owe a result, are not known"
    );
    return;
  }
  const listed = new Set(population.map((target) => target.label));
  const unlisted = new Map<string, Set<string>>();
  for (const { attempt, target } of placed) {
    if (target === undefined || listed.has(target)) continue;
    const rows = unlisted.get(target) ?? new Set<string>();
    unlisted.set(target, rows);
    rows.add(attempt.identity);
  }
  for (const [target, rows] of [...unlisted].sort(([a], [b]) => a.localeCompare(b))) {
    findings.note(
      `${plural(rows.size, "row")} ran in ${target}, which the population does not list`
    );
  }
  const withResult = new Set(placed.flatMap((entry) => entry.candidates));
  for (const target of population) {
    if (!withResult.has(target.label)) {
      findings.note(`the population names ${target.label}, which has no result in the rows read`);
    }
  }
}

/** The rows that ran: each row's attempts summed but a skipped one's. A row the population places
 *  in more than one target takes their stack when they share one. */
function countRows(placed: readonly Placed[], stackOf: Figures["stackOf"]): Row[] {
  const rows = new Map<string, { row: Omit<Row, "ms">; ms: number; ran: boolean }>();
  for (const { attempt, target, candidates } of placed) {
    const key = `${target ?? ""}\u0000${attempt.identity}`;
    let entry = rows.get(key);
    if (entry === undefined) {
      const stacks = new Set(candidates.map(stackOf));
      const stack =
        target !== undefined ? stackOf(target) : stacks.size === 1 ? [...stacks][0] : undefined;
      entry = {
        ms: 0,
        ran: false,
        row: {
          identity: attempt.identity,
          project: attempt.project,
          spec: attempt.spec,
          stack,
          target,
        },
      };
      rows.set(key, entry);
    }
    if (attempt.status !== "skipped") {
      entry.ms += attempt.durationMs;
      entry.ran = true;
    }
  }
  return [...rows.values()]
    .filter((entry) => entry.ran)
    .map((entry) => ({ ...entry.row, ms: entry.ms }));
}

function groupRows(rows: readonly Row[], name: (row: Row) => string): Group[] {
  const groups = new Map<string, { ms: number; rows: Row[] }>();
  for (const row of rows) {
    const entry = groups.get(name(row)) ?? { ms: 0, rows: [] };
    groups.set(name(row), entry);
    entry.ms += row.ms;
    entry.rows.push(row);
  }
  return [...groups]
    .map(([key, entry]) => ({ key, ...entry }))
    .sort((a, b) => b.ms - a.ms || a.key.localeCompare(b.key));
}

/** Each record's target time: its BEP attempts, the last one's first row that ran, and the time
 *  the last one ran no row. A result a cache served has no time of this run's: its start is this
 *  run's and its duration and rows the stored run's, so its timing is UNKNOWN. */
function targetTimings(
  records: ReadonlyMap<string, TargetRecord>,
  blobAttempts: readonly BlobAttempt[],
  stackOf: Figures["stackOf"],
  findings: Findings
): Timing[] {
  const beps = new Map<string, Map<string, BepAttempt[]>>();
  return [...records.values()]
    .sort((a, b) => a.label.localeCompare(b.label))
    .map((record) => {
      const bep = beps.get(record.bep) ?? bepAttempts(record.bep);
      beps.set(record.bep, bep);
      const attempts = bep.get(record.label) ?? [];
      const last = attempts.at(-1);
      if (last === undefined) {
        findings.note(
          `UNKNOWN: ${record.bep} holds no test result of ${record.label}, so its run time is not known`
        );
      } else if (last.cached) {
        findings.note(
          `UNKNOWN: ${record.label}'s test result in ${record.bep} came from a cache, so its run time and its first row's start are a stored run's, not this run's`
        );
      }
      const run = last?.cached === false ? last : undefined;
      const ran = blobAttempts.filter(
        (attempt) => attempt.record === record && attempt.status !== "skipped"
      );
      const first =
        ran.length === 0 ? undefined : Math.min(...ran.map((attempt) => attempt.startMs));
      return {
        attempts: run === undefined ? [] : attempts,
        durationMs: run?.durationMs,
        firstRowMs: run === undefined || first === undefined ? undefined : first - run.startMs,
        label: record.label,
        outsideMs:
          run === undefined || ran.length === 0 ? undefined : run.durationMs - coveredMs(ran),
        stack: stackOf(record.label),
      };
    });
}

/** `setup.py`'s seed measures and `prof.py`'s requests within each row, over the records' attempts
 *  that were not skipped, however short: a budget that skipped fast rows would pass on their seeds. */
function seedMeasures(
  blobAttempts: readonly BlobAttempt[],
  placed: readonly Placed[],
  reportGiven: boolean,
  stackOf: Figures["stackOf"],
  findings: Findings
): SeedFigures {
  const logs = new Map<string, ServerLog>();
  const unread = new Map<
    string,
    { target: string; worker: number; path: string; why: "missing" | "empty"; rows: number }
  >();
  // Each block's first seed in a worker of a target and project is the block's: its calls are left
  // out of its row's seed calls. A later seed of the block in the same worker is the row's own, as
  // a seed that runs in every row is; any seed of a block after its first in a target and project
  // is a repeated block.
  const blockSeedOf = new Map<BlobAttempt, BlockStep[]>();
  const seededIn = new Map<string, { workers: Set<number>; seeds: number }>();
  for (const attempt of [...blobAttempts].sort((a, b) => a.startMs - b.startMs)) {
    for (const step of attempt.blockSeeds) {
      const key = JSON.stringify([attempt.record.label, attempt.project, step.block]);
      const seen = seededIn.get(key) ?? { seeds: 0, workers: new Set<number>() };
      seededIn.set(key, seen);
      seen.seeds += 1;
      if (seen.workers.has(attempt.workerIndex)) continue;
      seen.workers.add(attempt.workerIndex);
      blockSeedOf.set(attempt, [...(blockSeedOf.get(attempt) ?? []), step]);
    }
  }
  const repeatedBlocks = [...seededIn]
    .filter(([, seen]) => seen.seeds > 1)
    .map(([key, seen]) => {
      const [target, project, block] = JSON.parse(key) as [string, string, string];
      return { block, project, seeds: seen.seeds, target };
    });
  const rows = blobAttempts
    .filter((attempt) => attempt.status !== "skipped")
    .sort(
      (a, b) =>
        a.record.label.localeCompare(b.record.label) ||
        a.startMs - b.startMs ||
        a.identity.localeCompare(b.identity)
    )
    .map((attempt): SeedRow => {
      const seedPhaseMs = attempt.nav === undefined ? 0 : attempt.nav.startMs - attempt.hooksEndMs;
      const firstPage =
        attempt.nav === undefined ? "" : attempt.nav.address.replace(ADDRESS_ID, ":id");
      // A target's stack comes from its label in the population index, never from a page's state.
      if (stackOf(attempt.record.label) === "stub") {
        const served = { count: 0, dbMs: 0, ms: 0, nodeCount: 0, nodeMs: 0 };
        return {
          attempt,
          firstPage,
          restoreCalls: 0,
          seed: new Map(),
          seedPhaseMs,
          served,
          stub: true,
        };
      }
      const worker = attempt.parallelIndex;
      const path = join(
        attempt.record.dir,
        "test.outputs",
        "dispatch-e2e-record",
        "workers",
        `worker-${worker}`,
        "dispatch.log"
      );
      const log = logs.get(path) ?? serverLog(path);
      logs.set(path, log);
      if (typeof log === "string") {
        const entry = unread.get(path) ?? {
          path,
          rows: 0,
          target: attempt.record.label,
          why: log,
          worker,
        };
        unread.set(path, entry);
        entry.rows += 1;
        return {
          attempt,
          firstPage,
          restoreCalls: undefined,
          seed: undefined,
          seedPhaseMs,
          served: undefined,
          stub: false,
        };
      }
      const seed = new Map<string, number>();
      let restoreCalls = 0;
      const seedEnd = attempt.nav?.startMs ?? attempt.startMs + attempt.durationMs;
      const rowEnd = attempt.startMs + attempt.durationMs;
      const served = { count: 0, dbMs: 0, ms: 0, nodeCount: 0, nodeMs: 0 };
      const ofTheBlock = blockSeedOf.get(attempt) ?? [];
      const during = (steps: readonly BlockStep[], whenMs: number): boolean =>
        steps.some((step) => whenMs >= step.startMs && whenMs <= step.startMs + step.durationMs);
      for (let index = firstAt(log, attempt.startMs); index < log.length; index++) {
        const request = log[index];
        if (request === undefined || request.whenMs > Math.max(seedEnd, rowEnd)) break;
        if (
          request.node &&
          request.whenMs <= seedEnd &&
          HARNESS_HOOKS[`${request.method} ${request.route}`] !== true &&
          !during(ofTheBlock, request.whenMs)
        ) {
          if (during(attempt.blockRestores, request.whenMs)) restoreCalls += 1;
          else seed.set(request.route, (seed.get(request.route) ?? 0) + 1);
        }
        // A WebSocket's upgrade logs the socket's whole life as its elapsed time.
        if (request.whenMs <= rowEnd && request.status !== 101) {
          served.count += 1;
          served.ms += request.elapsedMs;
          served.dbMs += request.dbMs;
          if (request.node) {
            served.nodeCount += 1;
            served.nodeMs += request.elapsedMs;
          }
        }
      }
      return { attempt, firstPage, restoreCalls, seed, seedPhaseMs, served, stub: false };
    });
  for (const { path, rows: count, target, why, worker } of unread.values()) {
    findings.note(
      why === "missing"
        ? `UNKNOWN: ${target} left no server log for worker ${worker} (${path}), so the seed calls of its ${plural(count, "row")} there are not known`
        : `UNKNOWN: ${path} of ${target} holds no request line, so the seed calls of its ${plural(count, "row")} on worker ${worker} are not known`
    );
  }
  const known = rows.filter((row) => row.seed !== undefined);
  const groups = new Map<string, SeedGroup>();
  for (const row of known) {
    // A row that sent no seed call repeats no seed, whatever page it opens first.
    if (row.seed === undefined || row.seed.size === 0) continue;
    const calls = [...(row.seed ?? [])].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
    const key = JSON.stringify([row.attempt.spec, row.attempt.project, calls, row.firstPage]);
    const entry = groups.get(key) ?? {
      firstPage: row.firstPage,
      project: row.attempt.project,
      rows: [],
      seed: new Map(calls),
      spec: row.attempt.spec,
    };
    groups.set(key, entry);
    // A retried row's attempts share their seed calls and first page: the row is one row of its
    // group, never a duplicate of itself.
    if (!entry.rows.some((other) => other.attempt.identity === row.attempt.identity))
      entry.rows.push(row);
  }
  const duplicates = [...groups.values()]
    .filter((entry) => entry.rows.length > 1)
    .sort(
      (a, b) =>
        b.rows.length - a.rows.length ||
        a.spec.localeCompare(b.spec) ||
        a.project.localeCompare(b.project)
    );
  if (rows.length === 0 || known.length === 0) findings.incomplete = true;
  return {
    blockSeeds: seededIn.size,
    restoreCalls: sum(rows.map((row) => row.restoreCalls ?? 0)),
    restoreRows: distinctRows(rows.filter((row) => (row.restoreCalls ?? 0) > 0)),
    duplicateRows: distinctRows(duplicates.flatMap((entry) => entry.rows)),
    duplicates,
    repeatedBlocks,
    known,
    phaseMs: sum(rows.map((row) => row.seedPhaseMs)),
    phaseUnknown: reportGiven
      ? placed.filter(({ attempt, target }) => target === undefined && attempt.status !== "skipped")
          .length
      : 0,
    rows,
  };
}

/** How many rows `attempts` are attempts of: a retried row is one row. */
const distinctRows = (attempts: readonly SeedRow[]): number =>
  new Set(attempts.map((row) => row.attempt.identity)).size;

const seedCount = (row: SeedRow): number | undefined =>
  row.seed === undefined ? undefined : sum([...row.seed.values()]);

/** One budget's verdict: passed when the figure read is over the limit, else UNKNOWN when a part
 *  of the figure could not be read, else met. */
function verdict(
  flag: string,
  limit: string,
  passed: readonly string[] | undefined,
  unknown: string | undefined,
  met: string
): Budget {
  if (passed !== undefined && passed.length > 0)
    return { flag, limit, lines: passed, verdict: "passed" };
  if (unknown !== undefined) return { flag, limit, lines: [unknown], verdict: "unknown" };
  return { flag, limit, lines: [met], verdict: "met" };
}

function judgeBudgets(options: Options, figures: Figures): Budget[] {
  const { rows, totalMs, seed } = figures;
  const timing = figures.timing ?? [];
  const known = rows.length > 0;
  // A report that lacks rows the run's blob reports hold, or a record with no blob report, gives
  // too few row-seconds, so a figure over them is not met, and a share over them is not passed
  // either.
  const lacking =
    [
      figures.missingRows > 0
        ? `the report lacks ${plural(figures.missingRows, "row")} the records' blob reports hold`
        : "",
      figures.blobless.length > 0
        ? `the rows of ${figures.blobless.join(", ")}, which left no blob report, are not known`
        : "",
    ]
      .filter(Boolean)
      .join(", and ") || undefined;
  const budgets: Budget[] = [];
  const say = (name: string): string => options.spelled[name] ?? "";
  if (options.budget !== undefined) {
    const limit = say("budget");
    const head = `budget --budget ${limit}:`;
    budgets.push(
      verdict(
        "--budget",
        limit,
        known && totalMs > options.budget * 1000
          ? [`${head} passed, ${seconds(totalMs)} row-seconds is over ${limit}`]
          : undefined,
        !known
          ? `${head} UNKNOWN, no row-seconds were read`
          : lacking === undefined
            ? undefined
            : `${head} UNKNOWN, ${seconds(totalMs)} row-seconds were read, and ${lacking}`,
        `${head} met, ${seconds(totalMs)} row-seconds`
      )
    );
  }
  if (options.realBudget !== undefined) {
    const limit = say("real-budget");
    const head = `budget --real-budget ${limit}:`;
    const counted = rows.filter((row) => REAL_BUDGET_PROJECTS.includes(row.project));
    const realMs = sum(counted.filter((row) => row.stack === "real").map((row) => row.ms));
    const stackless = counted.filter((row) => row.stack === undefined).length;
    const figure = `the chromium and iphone rows of real-stack targets take ${seconds(realMs)} row-seconds`;
    budgets.push(
      verdict(
        "--real-budget",
        limit,
        realMs > options.realBudget * 1000
          ? [`${head} passed, ${figure}, over ${limit}`]
          : undefined,
        !known
          ? `${head} UNKNOWN, no row-seconds were read`
          : stackless > 0
            ? `${head} UNKNOWN, ${figure}, but ${plural(stackless, "row")} of chromium or iphone ${stackless === 1 ? "has" : "have"} no known stack`
            : lacking === undefined
              ? undefined
              : `${head} UNKNOWN, ${figure}, and ${lacking}`,
        `${head} met, ${figure}`
      )
    );
  }
  if (options.targetMax !== undefined) {
    const limit = say("target-max");
    const head = `budget --target-max ${limit}:`;
    const most = options.targetMax * 1000;
    const unknown = timing.filter((t) => t.durationMs === undefined).map((t) => t.label);
    // Every attempt of a target, not only the last: a fast retry does not hide a slow attempt.
    const longest = Math.max(...timing.flatMap((t) => t.attempts.map((a) => a.durationMs)));
    budgets.push(
      verdict(
        "--target-max",
        limit,
        timing.flatMap((t) =>
          t.attempts
            .filter((a) => a.durationMs > most)
            .map((a) =>
              t.attempts.length === 1
                ? `${head} passed by ${t.label}, which ran ${seconds(a.durationMs)} s`
                : `${head} passed by ${t.label}, whose attempt ${a.attempt} of ${t.attempts.length} ran ${seconds(a.durationMs)} s`
            )
        ),
        unknown.length > 0 || timing.length === 0
          ? `${head} UNKNOWN, no target read ran over ${limit} s, but the run time of ${unknown.join(", ") || "every target"} is not known`
          : undefined,
        `${head} met, the longest target ran ${seconds(longest)} s`
      )
    );
  }
  if (options.startBudget !== undefined) {
    const budget = options.startBudget;
    const limit = say("start-budget");
    const unknown = timing
      .filter((t) => t.stack === undefined || t.firstRowMs === undefined)
      .map((t) => t.label);
    const latest = (stack: Stack): string => {
      const starts = timing
        .filter((t) => t.stack === stack && t.firstRowMs !== undefined)
        .map((t) => t.firstRowMs ?? 0);
      return starts.length === 0
        ? `no target (${stack})`
        : `${Math.round(Math.max(...starts))} ms (${stack})`;
    };
    const passed: string[] = [];
    for (const t of timing) {
      if (t.stack !== undefined && t.firstRowMs !== undefined && t.firstRowMs > budget[t.stack]) {
        passed.push(
          `budget --start-budget ${t.stack}=${budget[t.stack]}: passed by ${t.label}, whose first row started ${Math.round(t.firstRowMs)} ms after the target`
        );
      }
    }
    budgets.push(
      verdict(
        "--start-budget",
        limit,
        passed,
        unknown.length > 0 || timing.length === 0
          ? `budget --start-budget ${limit}: UNKNOWN, no target read started its first row late, but the stack or the start of ${unknown.join(", ") || "every target"} is not known`
          : undefined,
        `budget --start-budget ${limit}: met, the latest first rows started ${latest("real")} and ${latest("stub")} after their targets`
      )
    );
  }
  if (options.overhead !== undefined) {
    const limit = say("overhead");
    const head = `budget --overhead ${limit}:`;
    const unknown = timing.filter((t) => t.outsideMs === undefined).map((t) => t.label);
    const share = sum(timing.map((t) => t.outsideMs ?? 0)) / totalMs;
    budgets.push(
      verdict(
        "--overhead",
        limit,
        known && lacking === undefined && share > options.overhead
          ? [`${head} passed, time outside rows is ${percent(share)} of row-seconds`]
          : undefined,
        !known || unknown.length > 0 || timing.length === 0
          ? `${head} UNKNOWN, the time outside rows of ${unknown.join(", ") || "every target"} or the row-seconds are not known`
          : lacking === undefined
            ? undefined
            : `${head} UNKNOWN, time outside rows is ${percent(share)} of the row-seconds read, and ${lacking}`,
        `${head} met, time outside rows is ${percent(share)} of row-seconds`
      )
    );
  }
  if (options.seedShare !== undefined && seed !== undefined) {
    const limit = say("seed-share");
    const head = `budget --seed-share ${limit}:`;
    const share = seed.phaseMs / totalMs;
    budgets.push(
      verdict(
        "--seed-share",
        limit,
        known && lacking === undefined && share > options.seedShare
          ? [`${head} passed, the seed phase is ${percent(share)} of row-seconds`]
          : undefined,
        !known || seed.phaseUnknown > 0 || seed.rows.length === 0
          ? `${head} UNKNOWN, the seed phase of ${plural(seed.phaseUnknown, "row")} no blob report holds, or the row-seconds, are not known`
          : lacking === undefined
            ? undefined
            : `${head} UNKNOWN, the seed phase is ${percent(share)} of the row-seconds read, and ${lacking}`,
        `${head} met, the seed phase is ${percent(share)} of row-seconds`
      )
    );
  }
  if (options.seedRequests !== undefined && seed !== undefined) {
    const limit = say("seed-requests");
    const head = `budget --seed-requests ${limit}:`;
    const most = options.seedRequests;
    const over = seed.known
      .filter((row) => (seedCount(row) ?? 0) > most)
      .sort(
        (a, b) => (seedCount(b) ?? 0) - (seedCount(a) ?? 0) || a.attempt.startMs - b.attempt.startMs
      );
    const worst = over[0];
    const unknown = distinctRows(seed.rows.filter((row) => row.seed === undefined));
    budgets.push(
      verdict(
        "--seed-requests",
        limit,
        worst === undefined
          ? undefined
          : [
              `${head} passed by ${plural(distinctRows(over), "row")}; the most, ${seedCount(worst)}, by ${JSON.stringify(worst.attempt.identity)} (retry ${worst.attempt.retry})`,
            ],
        unknown > 0 || seed.known.length === 0
          ? `${head} UNKNOWN, no row read is over it, but the seed calls of ${plural(unknown, "row")} are not known`
          : figures.blobless.length > 0
            ? `${head} UNKNOWN, no row read is over it, but ${figures.blobless.join(", ")} left no blob report, so the seed calls of its rows are not known`
            : undefined,
        `${head} met, no row sends more than ${limit} requests before its first page`
      )
    );
  }
  if (options.noDuplicateSeeds && seed !== undefined) {
    const head = "budget --no-duplicate-seeds:";
    const unknown = distinctRows(seed.rows.filter((row) => row.seed === undefined));
    const many = seed.duplicateRows === 1 ? "is" : "are";
    budgets.push(
      verdict(
        "--no-duplicate-seeds",
        "",
        seed.duplicates.length === 0 && seed.repeatedBlocks.length === 0
          ? undefined
          : [
              `${head} passed, ${plural(seed.duplicateRows, "row")} ${many} in ${plural(seed.duplicates.length, "duplicate seed group")}${seed.repeatedBlocks.length === 0 ? "" : `, and ${plural(seed.repeatedBlocks.length, "block")} ${seed.repeatedBlocks.length === 1 ? "is" : "are"} seeded more than once in a target and project`}`,
              ...seed.repeatedBlocks.map(
                (block) =>
                  `repeated block ${block.block} [${block.project}] in ${block.target}: seeded ${block.seeds} times`
              ),
            ],
        unknown > 0 || seed.known.length === 0
          ? `${head} UNKNOWN, no two rows read share a seed, but the seed calls of ${plural(unknown, "row")} are not known`
          : figures.blobless.length > 0
            ? `${head} UNKNOWN, no two rows read share a seed, but ${figures.blobless.join(", ")} left no blob report, so the seed calls of its rows are not known`
            : undefined,
        `${head} met, no two rows of one spec and project send the same seed calls and open the same first page`
      )
    );
  }
  return budgets;
}

/** The figures as the lines stdout prints. */
function textLines(figures: Figures): string[] {
  const { rows, totalMs, stackOf, timing, seed } = figures;
  const share = (ms: number): string => percent(ms / totalMs);
  const lines = [
    `row-seconds ${rows.length > 0 ? seconds(totalMs) : "UNKNOWN"} over ${plural(rows.length, "row")} that ran`,
  ];
  if (rows.length === 0) return lines;
  const line = (kind: string, name: string, entry: Group): string =>
    `${kind} ${name}: ${seconds(entry.ms)} row-seconds, ${share(entry.ms)}, ${plural(entry.rows.length, "row")}`;
  for (const entry of figures.byStack) lines.push(line("stack", entry.key, entry));
  for (const entry of figures.byProject) lines.push(line("project", entry.key, entry));
  for (const entry of figures.byTarget) {
    const stack = entry.key === "UNKNOWN" ? entry.rows[0]?.stack : stackOf(entry.key);
    lines.push(line("target", `${entry.key} (${stack ?? "UNKNOWN"})`, entry));
  }
  for (const entry of figures.bySpec) {
    const projects = [...new Set(entry.rows.map((row) => row.project))].sort();
    lines.push(`${line("spec", entry.key, entry)}, projects ${projects.join(" ")}`);
  }
  if (timing !== undefined) {
    for (const t of timing) {
      lines.push(
        `timing ${t.label} (${t.stack ?? "UNKNOWN"}): ran ${t.durationMs === undefined ? "UNKNOWN" : `${seconds(t.durationMs)} s`}, ` +
          `first row ${t.firstRowMs === undefined ? "UNKNOWN" : `${Math.round(t.firstRowMs)} ms`} after the target started, ` +
          `${t.outsideMs === undefined ? "UNKNOWN" : `${seconds(t.outsideMs)} s`} outside rows`
      );
    }
    const unknown = timing.filter((t) => t.outsideMs === undefined).map((t) => t.label);
    const outsideMs = sum(timing.map((t) => t.outsideMs ?? 0));
    lines.push(
      unknown.length > 0
        ? `time outside rows: UNKNOWN, the timing of ${unknown.join(", ")} is not known`
        : `time outside rows: ${seconds(outsideMs)} s, ${share(outsideMs)} of row-seconds`
    );
  }
  if (seed !== undefined) {
    lines.push(
      seed.rows.length === 0
        ? "seed phase: UNKNOWN, the records hold no attempt that was not skipped"
        : `seed phase: ${seconds(seed.phaseMs)} s, ${share(seed.phaseMs)} of row-seconds, over ${plural(distinctRows(seed.rows), "row")}`
    );
    lines.push(
      seed.known.length === 0
        ? "duplicate seed groups: UNKNOWN, the seed calls of no row are known"
        : `duplicate seed groups: ${seed.duplicateRows.toLocaleString("en-US")} of ${plural(distinctRows(seed.known), "row")} whose seed calls are known`
    );
    if (seed.blockSeeds > 0) {
      lines.push(
        `block seeds: ${plural(seed.blockSeeds, "block")} seeded in a target and project, ${seed.repeatedBlocks.length} of them more than once`
      );
    }
    if (seed.restoreCalls > 0) {
      lines.push(
        `block restores: ${plural(seed.restoreCalls, "call")} in the restore steps of ${plural(seed.restoreRows, "row")}, each in its row's seed phase and in no row's seed calls`
      );
    }
    for (const entry of seed.duplicates) {
      const calls = [...entry.seed].map(([route, count]) => `${route} x${count}`).join(", ");
      lines.push(
        `group ${entry.spec} [${entry.project}]: ${plural(entry.rows.length, "row")}, ${plural(sum([...entry.seed.values()]), "seed call")}` +
          `${calls === "" ? "" : ` (${calls})`}, first page ${entry.firstPage === "" ? "none" : entry.firstPage}`
      );
    }
    for (const row of seed.rows) {
      const head = `row ${JSON.stringify(row.attempt.identity)} (retry ${row.attempt.retry}, ${row.attempt.record.label}): seed phase ${Math.round(row.seedPhaseMs)} ms, `;
      const count = seedCount(row);
      const served = row.served;
      lines.push(
        count === undefined || served === undefined
          ? `${head}seed requests UNKNOWN`
          : row.stub
            ? `${head}${plural(count, "seed request")}; served 0 requests, a stubbed target has no server`
            : `${head}${plural(count, "seed request")}; served ${plural(served.count, "request")} in ${Math.round(served.ms)} ms ` +
              `(${Math.round(served.dbMs)} ms in the database), ${served.nodeCount} of them in ${Math.round(served.nodeMs)} ms from the test's own process`
      );
    }
  }
  return lines;
}

/** The figures as the one JSON document `--json` prints. */
function jsonDocument(
  figures: Figures,
  budgets: readonly Budget[],
  problems: readonly string[]
): string {
  const { rows, totalMs, stackOf, timing, seed } = figures;
  const known = rows.length > 0;
  const entries = (list: readonly Group[], extra: (entry: Group) => object = () => ({})) =>
    list.map((entry) => ({
      name: entry.key,
      rows: entry.rows.length,
      seconds: entry.ms / 1000,
      share: entry.ms / totalMs,
      ...extra(entry),
    }));
  const timingUnknown = (timing ?? []).some((t) => t.outsideMs === undefined);
  const outsideMs = sum((timing ?? []).map((t) => t.outsideMs ?? 0));
  return JSON.stringify(
    {
      budgets: budgets.map(({ flag, limit, verdict: said, lines }) => ({
        flag,
        limit,
        message: lines,
        verdict: said,
      })),
      byRow: [...rows]
        .sort((a, b) => b.ms - a.ms || a.identity.localeCompare(b.identity))
        .map((row) => ({
          name: row.identity,
          seconds: row.ms / 1000,
          stack: row.stack ?? "UNKNOWN",
          target: row.target ?? "UNKNOWN",
        })),
      byProject: entries(figures.byProject),
      bySpec: entries(figures.bySpec, (entry) => ({
        projects: [...new Set(entry.rows.map((row) => row.project))].sort(),
      })),
      byStack: entries(figures.byStack),
      byTarget: entries(figures.byTarget, (entry) => ({
        stack: stackOf(entry.key) ?? entry.rows[0]?.stack ?? "UNKNOWN",
      })),
      problems,
      rowSeconds: known ? totalMs / 1000 : null,
      rows: rows.length,
      seed:
        seed === undefined
          ? null
          : {
              attempts: seed.rows.map((row) => ({
                blockState: row.attempt.blockState,
                firstPage: row.firstPage,
                identity: row.attempt.identity,
                retry: row.attempt.retry,
                restoreCalls: row.restoreCalls ?? null,
                seedCalls: row.seed === undefined ? null : Object.fromEntries(row.seed),
                seedPhaseMs: row.seedPhaseMs,
                seedRequests: seedCount(row) ?? null,
                served: row.served ?? null,
                target: row.attempt.record.label,
              })),
              blockSeeds: seed.blockSeeds,
              duplicateRows: seed.duplicateRows,
              groups: seed.duplicates.map((entry) => ({
                firstPage: entry.firstPage,
                project: entry.project,
                rows: entry.rows.length,
                seedCalls: Object.fromEntries(entry.seed),
                spec: entry.spec,
              })),
              known: distinctRows(seed.known),
              phaseSeconds: seed.phaseMs / 1000,
              repeatedBlocks: seed.repeatedBlocks,
              restoreCalls: seed.restoreCalls,
              restoreRows: seed.restoreRows,
              rows: distinctRows(seed.rows),
              share: known ? seed.phaseMs / totalMs : null,
            },
      timing:
        timing === undefined
          ? null
          : {
              outsideSeconds: timingUnknown ? null : outsideMs / 1000,
              share: timingUnknown || !known ? null : outsideMs / totalMs,
              targets: timing.map((t) => ({
                firstRowMs: t.firstRowMs ?? null,
                name: t.label,
                outsideSeconds: t.outsideMs === undefined ? null : t.outsideMs / 1000,
                seconds: t.durationMs === undefined ? null : t.durationMs / 1000,
                stack: t.stack ?? "UNKNOWN",
              })),
            },
    },
    null,
    2
  );
}

function measure(options: Options, output: Output): number {
  const findings = new Findings();
  let population: PopulationTarget[] | undefined;
  try {
    population = options.population === undefined ? undefined : readPopulation(options.population);
  } catch (error) {
    throw new Stop(messageOf(error));
  }
  const stacks = new Map((population ?? []).map((target) => [target.label, target.stack]));
  const stackOf = (label: string | undefined): Stack | undefined =>
    label === undefined ? undefined : stacks.get(label);
  const records = readRecords(options, population, findings);
  const haveRecords = options.records !== undefined || options.requests !== undefined;

  const blobAttempts: BlobAttempt[] = [];
  const blobless: string[] = [];
  for (const record of [...records.values()].sort((a, b) => a.label.localeCompare(b.label))) {
    const dir = join(record.dir, "test.outputs", "blob-report");
    const zips = isDirectory(dir)
      ? readdirSync(dir)
          .filter((name) => name.endsWith(".zip"))
          .sort()
      : [];
    // A record with no blob report is a target that ran no row the tool can read (a group whose
    // server never started writes test.xml and no blob): its rows would count 0, so the figures
    // are UNKNOWN, with a report or without.
    if (zips.length === 0) {
      blobless.push(record.label);
      findings.note(
        `UNKNOWN: ${record.label} left no blob report in ${dir}, so its rows are not known`,
        true
      );
    }
    for (const zip of zips) blobAttempts.push(...readBlob(join(dir, zip), record));
  }

  const { placed, missing } = placeAttempts(
    options,
    population,
    haveRecords,
    blobAttempts,
    findings
  );
  checkPopulation(population, placed, haveRecords, findings);
  const rows = countRows(placed, stackOf);
  if (rows.length === 0) {
    const source =
      options.report ?? [options.records, options.requests].filter(Boolean).join(" and ");
    findings.note(`UNKNOWN: no row of ${source} ran, so it shows no row-seconds`, true);
  }
  const figures: Figures = {
    byProject: groupRows(rows, (row) => row.project),
    bySpec: groupRows(rows, (row) => row.spec),
    byStack: groupRows(rows, (row) => row.stack ?? "UNKNOWN"),
    byTarget: groupRows(rows, (row) => row.target ?? "UNKNOWN"),
    blobless,
    missingRows: missing,
    rows,
    seed:
      options.requests === undefined
        ? undefined
        : seedMeasures(blobAttempts, placed, options.report !== undefined, stackOf, findings),
    stackOf,
    timing: haveRecords ? targetTimings(records, blobAttempts, stackOf, findings) : undefined,
    totalMs: sum(rows.map((row) => row.ms)),
  };

  const budgets = judgeBudgets(options, figures);
  const lines = textLines(figures);
  for (const budget of budgets) {
    if (budget.verdict !== "met")
      for (const said of budget.lines) findings.note(said, budget.verdict === "unknown");
    else lines.push(...budget.lines);
  }
  if (options.json) output.out(jsonDocument(figures, budgets, findings.lines));
  else for (const line of lines) output.out(line);
  for (const line of findings.lines) output.err(line);
  if (findings.incomplete) return 2;
  return budgets.some((budget) => budget.verdict === "passed") ? 1 : 0;
}

if (import.meta.main) process.exit(laneCost(process.argv.slice(2)));
