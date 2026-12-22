/** `bun e2e/tools/carry-timing.ts`, from packages/dispatch: the structural carry's timing rows,
 *  read in headless Chromium.
 *
 *  It times one full alignment at the alignment's size bound (999 by 999 and 9 by 99,999 tokens,
 *  1,000,000 entries each), the band's attempts up to its cell limit on two independent random
 *  texts (1,000 by 1,000 and 600 by 1,800 tokens), and `explainLogged` alone on an item of 999
 *  letters, one of which the page deleted deliberately beside an equal one, so it places it by the
 *  unique embedding of the copy into the item's 999 members, a table of 1,000,000 entries; each
 *  15 times after one run it does not time. It times three whole `planCarry` cases 7 times each:
 *  that 999-letter item, whose alignment's 999,000 entries the embedding's table follows; and the
 *  fallback on a 1,048,000-character item, the largest element a server write makes, where the
 *  page typed KEPT, and again where it typed 1,000 letters under the authorship mark, each of
 *  which the plan looks for among the update's spare characters. The page side is
 *  `CARRY_TIMING_PAGE` of `@legion/proof-editor/testing`, which this bundles in memory with
 *  `Bun.build`.
 *
 *  Who runs it: a builds-linux Job of the class its gates are set for (gVisor, 4 CPUs requested
 *  and 8 as the limit, 8 GiB, the Chromium of `@playwright/test` 1.64, 156.0.8078.4). Never CI or
 *  an issue pod: the load other work puts on those machines would read as the carry's. The spot
 *  class the Job runs in makes several types of node, and no node selector that admission takes
 *  tells them apart, so the Job hands in, through the downward API, its pod's node name as
 *  `CARRY_TIMING_NODE` (from `spec.nodeName`) and its container's CPU request and limit in
 *  millicores as `CARRY_TIMING_CPU_REQUEST` and `CARRY_TIMING_CPU_LIMIT`.
 *
 *  It times only in the pod and browser the e2 gates were measured in, since more cores hide a
 *  slowdown that garbage collection causes: the node's machine type is no shared-core type
 *  (`SHARED_CORE_TYPES` of carry-timing-pod.ts), the CPU request and limit are 4,000 and 8,000
 *  millicores, this process runs on x64, and Chromium sees 8 cores
 *  (`navigator.hardwareConcurrency`, read in every pass). It makes these checks before anything
 *  else (`podReadings`), the cores apart, which only a pass reads, and holds the figures the Job
 *  states to what the pod can read itself: the limit to the quota its cgroup enforces
 *  (`cgroupCpuLimit`), and the type the node's name begins to the machine type the metadata server
 *  names (`metadataMachineType`), where that server answers; where it does not, the run goes on
 *  with the name alone, and the line says the type is unverified. Otherwise it prints
 *  `CARRY-TIMING not run: …`, naming the condition, on stderr and exits 2.
 *
 *  Where the node's name reads exactly e2-standard and the metadata server confirms an
 *  e2-standard machine type, it times the page once and holds each case to Verification's gates:
 *  50 ms for the median of each alignment, band and embedding case and 1,000 ms for each whole
 *  `planCarry`'s, and 1.5 times that for the slowest run. The spot class seldom makes that node.
 *  On any other node, an e2-standard name the server does not confirm, a name GKE cut and one that
 *  holds no type (`unknown`) included, it also times c04d7c22's page, the file
 *  `CARRY_TIMING_BASELINE` names, in `PASSES` passes that each time both pages in turn, and scales
 *  each case's gates by c04d7c22's median there over its median on e2-standard (`judge`): the head
 *  passes where its time, against c04d7c22's on the same node, fits the margin c04d7c22 had on
 *  e2-standard, which asks nothing of the node's type, and which is never looser than the fixed
 *  gates. Before it times anything there it checks that the file is c04d7c22's page
 *  (`baselineProvenance`): its checkout stands at `C04D_COMMIT`, `git status` shows no change
 *  under packages/proof-editor and no entry there is marked assume-unchanged or skip-worktree, and
 *  the file's real path is that checkout's packages/proof-editor/tests/carry-timing-page.ts, which
 *  is the path it then bundles. Where the variable names no file, or one that fails that check, it
 *  times nothing and exits 2. Where c04d7c22's median of a case over the passes is over that case's
 *  e2-standard gate, or its slowest run of a case in a pass is over that pass's slowest gate, the
 *  node is too slow to judge: the head would be held to a bound c04d7c22's own run misses on this
 *  node. The run then judges nothing, prints `CARRY-TIMING not run: …`, naming each such case, and
 *  exits 2.
 *
 *  It prints one line, `CARRY-TIMING <json>`: each case with its sizes, its gates and its ratio,
 *  c04d7c22's medians on the node and on e2-standard, and each of the head's passes with its runs,
 *  its median and its slowest run, in milliseconds; c04d7c22's page, by its real path and its
 *  checkout's commit, and its runs on the node; the order of the passes; the node's name, type
 *  (the metadata server's machine type, else the start the name holds, else `unknown`, and
 *  whether the server verified it), cores, CPU request and limit, and architecture; the browser
 *  and its version; `navigator.hardwareConcurrency`; and the user agent. It exits 1, naming on
 *  stderr, with the node's type, each gate a case is over, and 0 otherwise. A page that throws,
 *  as it does for a case that did not run as the row needs, fails the run before the line. It
 *  writes nothing.
 */
import { readFileSync, realpathSync } from "node:fs";
import { dirname, join } from "node:path";
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";
import { chromium } from "@playwright/test";

import {
  cgroupCpuLimit,
  metadataMachineType,
  nodeType,
  SHARED_CORE_TYPES,
} from "./carry-timing-pod";

/** The alignment cases, each the unit's tokens and the target's, with the name the line gives it. */
const ALIGNMENTS = (
  [
    { alignment: "full", m: 999, n: 999 },
    { alignment: "full", m: 9, n: 99_999 },
    { alignment: "band", m: 1_000, n: 1_000 },
    { alignment: "band", m: 600, n: 1_800 },
  ] as const
).map((pair) => ({ ...pair, name: `${pair.alignment} ${pair.m} by ${pair.n}` }));
/** The timed runs of each alignment and embedding case, each after one run it does not time, and
 *  of each whole `planCarry`, which times every run: odd counts, so the middle run is the median. */
export const ALIGNMENT_RUNS = 15;
export const PLAN_RUNS = 7;

/** The letters of the item at the bound whose deleted letter the evidence path places: its
 *  embedding's (999 + 1)² entries are the alignment's bound. */
const EVIDENCE_LETTERS = 999;
const EMBEDDING_NAME = `embedding ${EVIDENCE_LETTERS} by ${EVIDENCE_LETTERS}`;
const EVIDENCE_NAME = `evidence ${EVIDENCE_LETTERS - 1} by ${EVIDENCE_LETTERS}`;

const FALLBACK_CHARACTERS = 1_048_000;
/** The fallback cases: the page's KEPT, and its letters under the authorship mark. */
const FALLBACKS = [
  { authored: undefined, name: "fallback" },
  { authored: 1_000, name: "fallback with 1000 authored letters" },
] as const;

/** Every case the tool times, by the name the line gives it, in the order it times them, with the
 *  gate it is held to: an alignment's, or a whole `planCarry`'s. */
export const CASES: readonly { readonly name: string; readonly gate: "alignment" | "plan" }[] = [
  ...ALIGNMENTS.map(({ name }) => ({ gate: "alignment" as const, name })),
  { gate: "alignment", name: EMBEDDING_NAME },
  { gate: "plan", name: EVIDENCE_NAME },
  ...FALLBACKS.map(({ name }) => ({ gate: "plan" as const, name })),
];
export const CASE_NAMES: readonly string[] = CASES.map(({ name }) => name);

/** The other writer's structs in the answer of the collected-answer case, the page's letters in the
 *  item that answer replaces, and the timed runs of its control, each after one it does not time. */
const COLLECTED_STRUCTS = 60_000;
const COLLECTED_LETTERS = 100;
export const CONTROL_RUNS = 3;
/** The one case only the head's page times, since c04d7c22's page reads no frame's delete set: the
 *  whole `planCarry` of a reconnect's answer in one frame that brings 60,000 structs of another
 *  writer, whose plan asks that frame's delete set at each token of the item it replaces and pairs
 *  a collected copy token. It is held to the alignment's gate, its time the page's decode of the
 *  delete set included, and in a paired run scaled by the ratio of `COLLECTED_RATIO_OF`, the one
 *  whole `planCarry` both pages time that aligns. Its control decodes that delete set again at each
 *  token the plan asks about, and must be over the case's gate, so the case shows the set is read
 *  once for the frame. */
export const COLLECTED_NAME = `collected answer of ${COLLECTED_STRUCTS} structs`;
const COLLECTED_CONTROL_NAME = `${COLLECTED_NAME}, decoded at each token`;
const COLLECTED_RATIO_OF = EVIDENCE_NAME;

/** The most a case's median run may take on e2-standard, in milliseconds: the carry's own speed. */
export const ALIGNMENT_GATE_MS = 50;
export const PLAN_GATE_MS = 1_000;

/** The most a case's slowest run may take, as a multiple of its gate: a few runs that other load
 *  on the node slowed pass while the median holds, and none of them may pass 1.5 times the gate. */
export const SLOWEST_PER_GATE = 1.5;

/** The node type the gates are set for, as `nodeType` reads it, where a run the metadata server
 *  confirms there times the head alone; on any other the run is paired with c04d7c22's page. */
const BASE_NODE_TYPE = "e2-standard";

/** The pod and browser the e2 gates were measured in, the Job `C04D_E2_MEDIANS` names: its CPU
 *  request and limit in millicores, as the downward API gives them with a divisor of 1m, the
 *  architecture as `process.arch` names it, and the cores Chromium sees. */
const BASE_CPU_REQUEST_MILLICORES = 4_000;
const BASE_CPU_LIMIT_MILLICORES = 8_000;
const BASE_ARCH = "x64";
const BASE_CORES = 8;

/** The passes of a paired run, each timing c04d7c22's page and the head's in turn, c04d7c22's
 *  first on odd passes: an odd count, so the middle pass's median is the median of them. */
export const PASSES = 5;

/** The most a ratio may be: the budget is e2-standard's, and a ratio above 1 means a loaded
 *  node, where the run counts only if the head passes the unscaled gate. */
const RATIO_CAP = 1;

/** `values`, a figure for each case, in the order of `CASE_NAMES`; it throws, naming `what`,
 *  where a case has none, a figure names no case, or a figure is not a positive number, so that
 *  no case goes ungated and no gate is scaled by nothing. */
export function caseRecord(
  what: string,
  values: Readonly<Record<string, number>>
): Record<string, number> {
  const missing = CASE_NAMES.filter((name) => !Object.hasOwn(values, name));
  const unknown = Object.keys(values).filter((name) => !CASE_NAMES.includes(name));
  if (missing.length > 0 || unknown.length > 0) {
    throw new Error(
      `${what}: no figure for ${JSON.stringify(missing)}, no case for ${JSON.stringify(unknown)}`
    );
  }
  const unusable = CASE_NAMES.filter(
    (name) => !(Number.isFinite(values[name]) && values[name] > 0)
  );
  if (unusable.length > 0) {
    throw new Error(`${what}: no positive figure for ${JSON.stringify(unusable)}`);
  }
  return Object.fromEntries(CASE_NAMES.map((name) => [name, values[name]]));
}

/** Each case's gate on e2-standard: Verification's bound on its median. */
export const E2_GATES: Readonly<Record<string, number>> = caseRecord(
  "E2_GATES",
  Object.fromEntries(
    CASES.map(({ gate, name }) => [name, gate === "alignment" ? ALIGNMENT_GATE_MS : PLAN_GATE_MS])
  )
);

/** c04d7c22's median of each case on e2-standard, the strict side of every ratio
 *  (Verification v40): its tool's one run in Job l3417-bt-c04d-timing-1-2p8xd, whose results the
 *  issue's evidence keeps. A later measurement never replaces it. */
export const C04D_E2_MEDIANS: Readonly<Record<string, number>> = caseRecord("C04D_E2_MEDIANS", {
  "full 999 by 999": 21.1,
  "full 9 by 99999": 38.2,
  "band 1000 by 1000": 25.3,
  "band 600 by 1800": 17.1,
  "embedding 999 by 999": 23.1,
  "evidence 998 by 999": 80.6,
  fallback: 796.6,
  "fallback with 1000 authored letters": 883.6,
});

/** The commit whose page a paired run times beside the head's. */
export const C04D_COMMIT = "c04d7c2232ac7176772f97e2a588cd6c7dec1a4e";

/** The page's package, whose sources the page bundles, and the page, each from the top of a
 *  checkout. */
const PAGE_PACKAGE = "packages/proof-editor";
const PAGE_IN_CHECKOUT = `${PAGE_PACKAGE}/tests/carry-timing-page.ts`;

/** One case as one pass of a page measured it: its sizes and each timed run. */
export interface Measured {
  readonly sizes: Readonly<Record<string, number>>;
  readonly times: readonly number[];
}

/** One pass of a page: every case it timed, by name. */
export type Pass = ReadonlyMap<string, Measured>;

/** The collected-answer case and its control as one pass of the head's page measured them. */
export interface CollectedPass {
  readonly case: Measured;
  readonly control: Measured;
}

/** The middle of `figures`, an odd count; it throws, naming `what`, for an even count. */
function middle(what: string, figures: readonly number[]): number {
  if (figures.length % 2 === 0) {
    throw new Error(`${what}: ${figures.length} figures, not an odd count with a middle one`);
  }
  return [...figures].sort((a, b) => a - b)[Math.floor(figures.length / 2)];
}

/** Each case's runs in `pass`, in the order of `CASES`; it throws, naming `what`, where the pass
 *  misses a case or holds a name no case has, so that no case goes unjudged. */
function caseRuns(what: string, pass: Pass): Measured[] {
  const unknown = [...pass.keys()].filter((name) => !CASE_NAMES.includes(name));
  if (unknown.length > 0) throw new Error(`${what}: no case for ${JSON.stringify(unknown)}`);
  return CASES.map(({ name }) => {
    const measured = pass.get(name);
    if (measured === undefined) throw new Error(`${what}: ${name} not measured`);
    return measured;
  });
}

/** Each case's median in `pass`, by name: what a pass of c04d7c22's page in a paired run gives
 *  `judge`. */
export function passMedians(pass: Pass): Record<string, number> {
  const runs = caseRuns("c04d7c22's pass", pass);
  return Object.fromEntries(
    CASES.map(({ name }, at) => [name, middle(`${name} in c04d7c22's pass`, runs[at].times)])
  );
}

/** A statistic of a case that is over its bound: the median, or the slowest run of a pass, its
 *  time unrounded, and the bound. */
export interface Over {
  readonly run: "median" | "slowest";
  readonly ms: number;
  readonly bound_ms: number;
  readonly pass?: number;
}

/** One of the head's passes of a case as the line records it, its times to a hundredth of a
 *  millisecond, with c04d7c22's median in the same pass and the ratio and slowest gate it gives. */
export interface PassTiming {
  readonly times_ms: readonly number[];
  readonly median_ms: number;
  readonly slowest_ms: number;
  readonly c04d_median_ms: number | null;
  readonly ratio: number;
  readonly slowest_gate_ms: number;
}

/** One case as the line records it: for the collected-answer case, with the case whose ratio it
 *  takes (`ratio_of`), whose c04d7c22 medians are its own. */
export interface CaseTiming {
  readonly name: string;
  readonly sizes: Readonly<Record<string, number>>;
  readonly ratio_of?: string;
  readonly c04d_e2_median_ms: number;
  readonly c04d_median_ms: number | null;
  readonly ratio: number;
  readonly gate_ms: number;
  readonly median_ms: number;
  readonly slowest_ms: number;
  readonly passes: readonly PassTiming[];
  readonly over: readonly Over[];
}

/** The collected-answer case as the line records it, with its control: its median over the head's
 *  passes, which must be over the case's gate, and each pass's runs. */
export interface CollectedTiming extends CaseTiming {
  readonly control: {
    readonly name: string;
    readonly sizes: Readonly<Record<string, number>>;
    readonly median_ms: number;
    readonly over_gate: boolean;
    readonly times_ms: readonly (readonly number[])[];
  };
}

/** `time` to a hundredth of a millisecond, as the line records a time. */
function round(time: number): number {
  return Math.round(time * 100) / 100;
}

/**
 * The timing of case `name` from its runs in each of the head's passes, `measured`: held to `gate`
 * on e2-standard, and in a paired run, where `baseline[i]` holds c04d7c22's median of each case in
 * the head's pass i, to that gate scaled by c04d7c22's medians of case `ratioOf` (`judge`).
 */
function timing(
  name: string,
  gate: number,
  ratioOf: string,
  measured: readonly Measured[],
  baseline: readonly Readonly<Record<string, number>>[] | undefined
): CaseTiming {
  const ratioFrom = (c04d: number) => Math.min(RATIO_CAP, c04d / C04D_E2_MEDIANS[ratioOf]);
  const passes = measured.map(({ times }, p) => {
    const c04d = baseline?.[p][ratioOf];
    const ratio = c04d === undefined ? 1 : ratioFrom(c04d);
    return {
      c04d,
      median: middle(`${name} in the head's pass ${p + 1}`, times),
      ratio,
      slowest: Math.max(...times),
      slowestGate: gate * SLOWEST_PER_GATE * ratio,
      times,
    };
  });
  const c04dMedian =
    baseline === undefined
      ? undefined
      : middle(
          `${ratioOf} over c04d7c22's passes`,
          baseline.map((medians) => medians[ratioOf])
        );
  const ratio = c04dMedian === undefined ? 1 : ratioFrom(c04dMedian);
  const scaled = gate * ratio;
  const median = middle(
    `${name} over the head's passes`,
    passes.map((pass) => pass.median)
  );
  const over: Over[] = [];
  if (median > scaled) over.push({ bound_ms: scaled, ms: median, run: "median" });
  for (const [p, { slowest, slowestGate }] of passes.entries()) {
    if (slowest <= slowestGate) continue;
    const pass = baseline === undefined ? {} : { pass: p + 1 };
    over.push({ bound_ms: slowestGate, ms: slowest, run: "slowest", ...pass });
  }
  return {
    c04d_e2_median_ms: C04D_E2_MEDIANS[ratioOf],
    c04d_median_ms: c04dMedian ?? null,
    gate_ms: scaled,
    median_ms: round(median),
    name,
    over,
    passes: passes.map((pass) => ({
      c04d_median_ms: pass.c04d ?? null,
      median_ms: round(pass.median),
      ratio: pass.ratio,
      slowest_gate_ms: pass.slowestGate,
      slowest_ms: round(pass.slowest),
      times_ms: pass.times.map(round),
    })),
    ratio,
    ...(ratioOf === name ? {} : { ratio_of: ratioOf }),
    sizes: measured[0].sizes,
    slowest_ms: round(Math.max(...passes.map((pass) => pass.slowest))),
  };
}

/** c04d7c22's per-pass medians as `judge` takes them, each checked to hold every case, and the
 *  same count of passes as the head's `heads`. */
function baselineOf(
  baseline: readonly Readonly<Record<string, number>>[] | undefined,
  heads: number
): Record<string, number>[] | undefined {
  const checked = baseline?.map((medians, at) => caseRecord(`c04d7c22's pass ${at + 1}`, medians));
  if (checked !== undefined && checked.length !== heads) {
    throw new Error(`${checked.length} passes of c04d7c22's page for ${heads} of the head's`);
  }
  return checked;
}

/**
 * Each case of `CASES` judged on one run. Without a baseline (e2-standard) a case's median and
 * slowest run are held to its gate of `e2Gates` and `SLOWEST_PER_GATE` times it. With one (a
 * paired run), `baseline[i]` holds c04d7c22's median of each case in the head's pass i: the
 * head's median of its per-pass medians is held to the e2 gate times c04d7c22's median of its
 * per-pass medians over its e2-standard median (`C04D_E2_MEDIANS`), and each pass's slowest run
 * to the e2 slowest gate times that pass's own ratio, so a pass that load slowed, which slows
 * c04d7c22 too, gets its own gate. Every ratio is at most `RATIO_CAP`. It throws where a pass
 * misses a case or names one the tool lacks, where the baseline's passes are not the head's, or
 * where a count of runs or of passes has no middle.
 */
export function judge(input: {
  readonly baseline: readonly Readonly<Record<string, number>>[] | undefined;
  readonly e2Gates: Readonly<Record<string, number>>;
  readonly head: readonly Pass[];
}): CaseTiming[] {
  const e2Gates = caseRecord("e2Gates", input.e2Gates);
  const baseline = baselineOf(input.baseline, input.head.length);
  const runs = input.head.map((pass, at) => caseRuns(`the head's pass ${at + 1}`, pass));
  return CASES.map(({ name }, at) =>
    timing(
      name,
      e2Gates[name],
      name,
      runs.map((pass) => pass[at]),
      baseline
    )
  );
}

/**
 * The collected-answer case (`COLLECTED_NAME`) judged on one run: held to `ALIGNMENT_GATE_MS` and
 * `SLOWEST_PER_GATE` times it, and in a paired run scaled as `judge` scales a case, by c04d7c22's
 * medians of `COLLECTED_RATIO_OF`, since c04d7c22's page has no such case. Its control's median of
 * its per-pass medians must be over the case's gate. It throws where a pass of the head's page did
 * not time the case, and as `judge` does.
 */
export function judgeCollected(input: {
  readonly baseline: readonly Readonly<Record<string, number>>[] | undefined;
  readonly head: readonly (CollectedPass | undefined)[];
}): CollectedTiming {
  const head = input.head.map((pass, at) => {
    if (pass === undefined)
      throw new Error(`the head's pass ${at + 1}: ${COLLECTED_NAME} not measured`);
    return pass;
  });
  const judged = timing(
    COLLECTED_NAME,
    ALIGNMENT_GATE_MS,
    COLLECTED_RATIO_OF,
    head.map((pass) => pass.case),
    baselineOf(input.baseline, head.length)
  );
  const median = middle(
    `${COLLECTED_CONTROL_NAME} over the head's passes`,
    head.map(({ control }, p) =>
      middle(`${COLLECTED_CONTROL_NAME} in the head's pass ${p + 1}`, control.times)
    )
  );
  return {
    ...judged,
    control: {
      median_ms: round(median),
      name: COLLECTED_CONTROL_NAME,
      over_gate: median > judged.gate_ms,
      sizes: head[0].control.sizes,
      times_ms: head.map(({ control }) => control.times.map(round)),
    },
  };
}

/** What one pass of a page in Chromium measured: every case's sizes and times, the
 *  collected-answer case and its control where the page has it, the browser, and the cores
 *  Chromium saw and its user agent. */
export interface Measurement {
  readonly pass: Pass;
  readonly collected?: CollectedPass;
  readonly browser: string;
  readonly machine: { readonly hardwareConcurrency: number; readonly userAgent: string };
}

/** What a run reads of the pod it runs in: its node's name, its container's CPU request and
 *  limit in millicores as the downward API gives them, undefined where the Job hands none, the
 *  architecture of this process, the CPU limit its cgroup enforces (`cgroupCpuLimit` of
 *  `carry-timing-pod.ts`), and the machine type the metadata server names (`metadataMachineType`
 *  there). `podReadings` reads each once. */
export interface Pod {
  readonly node: string;
  readonly cpuRequest: string | undefined;
  readonly cpuLimit: string | undefined;
  readonly arch: string;
  readonly cgroupCpuLimit: () => number | null | undefined;
  readonly machineType: () => Promise<string | undefined>;
}

/** The page a paired run is handed as c04d7c22's: the file, the commit its checkout must
 *  stand at, the environment git reads that checkout in, and how a pass of the page at a path is
 *  timed. `run` hands `measure` the real path `baselineProvenance` checked, never `page`, so the
 *  file timed is the file checked even where `page` is a link retargeted after the check. */
export interface Baseline {
  readonly page: string;
  readonly commit: string;
  readonly env: Readonly<Record<string, string | undefined>>;
  readonly measure: (path: string) => () => Promise<Measurement>;
}

/** How a run times a pass of the head's page, and c04d7c22's page where it is handed one. */
export interface Measurers {
  readonly head: () => Promise<Measurement>;
  readonly baseline: Baseline | undefined;
}

/** The page a run timed as c04d7c22's, as the line records it: its real path and its checkout's
 *  commit. */
export interface Provenance {
  readonly path: string;
  readonly commit: string;
}

/**
 * `baseline`'s page as the line records it, or why it is not the page of `baseline.commit`: no
 * file resolves from its path; the file is in no git checkout with a commit; that checkout stands
 * at another commit; `git status` shows a change under packages/proof-editor, whose sources the
 * page bundles; `git ls-files -v` marks an entry there assume-unchanged or skip-worktree, which
 * hides its edits from `git status`; or the file is not that checkout's
 * packages/proof-editor/tests/carry-timing-page.ts. So a path to the head's own page, or into a
 * checkout that failed and left the head's tree, is refused, and the head is never held to its
 * own times.
 */
export function baselineProvenance({ commit, env, page }: Baseline): Provenance | string {
  const refusal = (why: string) => `"${page}" is not the page of ${commit}: ${why}`;
  let path: string;
  try {
    path = realpathSync(page);
  } catch (error) {
    return refusal(`no file resolves from it (${(error as NodeJS.ErrnoException).code})`);
  }
  const git = (dir: string, ...args: string[]) => {
    const ran = Bun.spawnSync(["git", "-C", dir, ...args], {
      env,
      stderr: "pipe",
      stdin: "ignore",
      stdout: "pipe",
    });
    return {
      ok: ran.success,
      stderr: ran.stderr.toString().trim(),
      stdout: ran.stdout.toString().trimEnd(),
    };
  };
  const checkout = git(dirname(path), "rev-parse", "--show-toplevel", "HEAD");
  if (!checkout.ok) return refusal(`it is in no git checkout with a commit (${checkout.stderr})`);
  const [top, head] = checkout.stdout.split("\n");
  if (head !== commit) return refusal(`its checkout stands at ${head}`);
  const status = git(top, "status", "--porcelain", "--", PAGE_PACKAGE);
  if (!status.ok) return refusal(`git status failed in its checkout (${status.stderr})`);
  if (status.stdout !== "") {
    return refusal(
      `its checkout changes ${PAGE_PACKAGE} (${status.stdout.split("\n").join("; ")})`
    );
  }
  const entries = git(top, "ls-files", "-v", "--", PAGE_PACKAGE);
  if (!entries.ok) return refusal(`git ls-files failed in its checkout (${entries.stderr})`);
  // A lower-case tag is assume-unchanged and S is skip-worktree.
  const hidden = entries.stdout.split("\n").filter((line) => /^[a-zS] /.test(line));
  if (hidden.length > 0) {
    return refusal(
      `its checkout hides entries of ${PAGE_PACKAGE} from git status (${hidden.join("; ")})`
    );
  }
  if (path !== join(realpathSync(top), PAGE_IN_CHECKOUT)) {
    return refusal(`it is ${path}, not its checkout's ${PAGE_IN_CHECKOUT}`);
  }
  return { commit: head, path };
}

/**
 * The machine type the metadata server names for `pod`, undefined where it names none, or why the
 * run is refused: every check of what the Job states and of what the pod reads itself. The node's
 * name `nameType` holds no shared-core type; the CPU request and limit are the e2 gates' Job's;
 * this process runs on x64; the pod's cgroup can be read and enforces the CPU limit the Job
 * states; and the server names no shared-core machine type and none that `nameType` does not
 * begin. A run makes them before it decides whether to pair, which the server's answer decides
 * for an e2-standard name.
 */
async function podReadings(
  pod: Pod,
  nameType: string | undefined
): Promise<{ readonly machineType: string | undefined } | string> {
  if (nameType !== undefined && SHARED_CORE_TYPES.includes(nameType)) {
    return `node "${pod.node}" is of type ${nameType}, a shared-core type`;
  }
  if (
    pod.cpuRequest !== String(BASE_CPU_REQUEST_MILLICORES) ||
    pod.cpuLimit !== String(BASE_CPU_LIMIT_MILLICORES)
  ) {
    const millicores = (figure: string | undefined) =>
      figure === undefined ? "unset" : `${figure}m`;
    return `the pod's CPU request is ${millicores(pod.cpuRequest)} and its limit ${millicores(pod.cpuLimit)}, not ${BASE_CPU_REQUEST_MILLICORES}m and ${BASE_CPU_LIMIT_MILLICORES}m`;
  }
  if (pod.arch !== BASE_ARCH) return `this process runs on ${pod.arch}, not ${BASE_ARCH}`;
  const enforced = pod.cgroupCpuLimit();
  if (enforced === undefined) {
    return "the pod's cgroup CPU limit cannot be read, from cpu.max or the cfs quota";
  }
  if (enforced !== Number(pod.cpuLimit)) {
    return `the pod's cgroup enforces ${enforced === null ? "no CPU limit" : `a CPU limit of ${enforced}m`}, where the Job states ${pod.cpuLimit}m`;
  }
  const machineType = await pod.machineType();
  if (machineType !== undefined && SHARED_CORE_TYPES.includes(machineType)) {
    return `the metadata server names machine type ${machineType}, a shared-core type`;
  }
  // GKE cuts the type in a node's name to fit, so the name holds the start of the machine type.
  if (machineType !== undefined && nameType !== undefined && !machineType.startsWith(nameType)) {
    return `node "${pod.node}" reads as type ${nameType}, but the metadata server names machine type ${machineType}`;
  }
  return { machineType };
}

/**
 * The run in `pod`. It times nothing and is refused (exit 2) where what the Job states or what the
 * pod reads itself does not hold (`podReadings`), and where a paired run has no c04d7c22 page or
 * the page fails `baselineProvenance`; it stops, refused, at the first pass in which Chromium
 * sees other than 8 cores; and it judges nothing, refused, where c04d7c22's median of a case is
 * over that case's e2-standard gate or its slowest run of a case in a pass is over that pass's
 * slowest gate.
 * Only an e2-standard name the metadata server confirms times the head's page once; on a node of
 * any other type, an unconfirmed e2-standard, a cut or `unknown` name included, it times `PASSES`
 * passes, each timing c04d7c22's page, from the real path the check resolved, and the head's in
 * turn, c04d7c22's first on odd passes. It judges the head (`judge`, and `judgeCollected` for the
 * case only the head's page has) and answers the line, each gate a case is over, a control that is
 * not over its case's gate, and the exit status. The main block is this on the pod and measurers
 * `podAndMeasurers` makes of the host, with Chromium as the measurers, so a row reaches every
 * choice the tool makes.
 */
export async function run(
  pod: Pod,
  measure: Measurers
): Promise<{ readonly code: 0 | 1 | 2; readonly stdout: string[]; readonly stderr: string[] }> {
  const nameType = nodeType(pod.node);
  const refuse = (reason: string) => ({
    code: 2 as const,
    stderr: [`CARRY-TIMING not run: ${reason}`],
    stdout: [],
  });
  const readings = await podReadings(pod, nameType);
  if (typeof readings === "string") return refuse(readings);
  // A name is the Job's word, so only an e2-standard the metadata server confirms gets the fixed
  // gates; paired gates are never looser than they are.
  const unpaired =
    nameType === BASE_NODE_TYPE &&
    (readings.machineType?.startsWith(`${BASE_NODE_TYPE}-`) ?? false);
  let paired:
    | { readonly provenance: Provenance; readonly measure: () => Promise<Measurement> }
    | undefined;
  if (!unpaired) {
    const given = measure.baseline;
    if (given === undefined) {
      const typed =
        nameType === BASE_NODE_TYPE
          ? `${BASE_NODE_TYPE}, which the metadata server does not confirm,`
          : (nameType ?? "unknown");
      return refuse(
        `the gates on node "${pod.node}" of type ${typed} need c04d7c22's page, and none was given`
      );
    }
    const provenance = baselineProvenance(given);
    if (typeof provenance === "string") return refuse(provenance);
    paired = { measure: given.measure(provenance.path), provenance };
  }
  const verified = readings.machineType !== undefined;
  const type = readings.machineType ?? nameType ?? "unknown";
  const typeNamed = `node type ${type}${verified ? "" : " (unverified)"}`;
  const order: string[] = [];
  const head: Measurement[] = [];
  const baseline: Measurement[] = [];
  const headTurn = { into: head, measure: measure.head, page: "head" };
  const turns =
    paired === undefined
      ? [headTurn]
      : Array.from({ length: PASSES }, (_, at) => {
          const c04dTurn = { into: baseline, measure: paired.measure, page: "c04d7c22" };
          return at % 2 === 0 ? [c04dTurn, headTurn] : [headTurn, c04dTurn];
        }).flat();
  for (const turn of turns) {
    order.push(turn.page);
    const measurement = await turn.measure();
    const cores = measurement.machine.hardwareConcurrency;
    if (cores !== BASE_CORES) {
      return refuse(`Chromium saw ${cores} cores timing the ${turn.page} page, not ${BASE_CORES}`);
    }
    turn.into.push(measurement);
  }
  const pairedBaseline =
    paired === undefined ? undefined : baseline.map(({ pass }) => passMedians(pass));
  const cases = judge({
    baseline: pairedBaseline,
    e2Gates: E2_GATES,
    head: head.map(({ pass }) => pass),
  });
  const collected = judgeCollected({
    baseline: pairedBaseline,
    head: head.map((measurement) => measurement.collected),
  });
  const c04dRuns = baseline.map(({ pass }, at) => caseRuns(`c04d7c22's pass ${at + 1}`, pass));
  // The paired gates are capped at e2-standard's, so where c04d7c22 itself misses a gate the head
  // would be held to a bound that its own baseline fails on this node, which says nothing of it.
  const medianMisses = cases.flatMap(({ c04d_median_ms, name }) =>
    c04d_median_ms !== null && c04d_median_ms > E2_GATES[name]
      ? [`${name} (${c04d_median_ms} ms, gate ${E2_GATES[name]} ms)`]
      : []
  );
  const slowestMisses = cases.flatMap(({ name, passes }, at) =>
    passes.flatMap(({ slowest_gate_ms }, p) => {
      const runs = c04dRuns[p];
      if (runs === undefined) return [];
      const slowest = Math.max(...runs[at].times);
      return slowest > slowest_gate_ms
        ? [`${name} (pass ${p + 1}: ${slowest} ms, gate ${slowest_gate_ms} ms)`]
        : [];
    })
  );
  const misses: string[] = [];
  if (medianMisses.length > 0) {
    misses.push(`c04d7c22's median is over its e2-standard gate for ${medianMisses.join(", ")}`);
  }
  if (slowestMisses.length > 0) {
    misses.push(
      `c04d7c22's slowest run is over its pass's slowest gate for ${slowestMisses.join(", ")}`
    );
  }
  if (misses.length > 0) return refuse(`${typeNamed} is too slow to judge: ${misses.join("; ")}`);
  const over = [...cases, collected].flatMap((timing) =>
    timing.over.map(
      ({ bound_ms, ms, pass, run }) =>
        `CARRY-TIMING ${timing.name} is over its gate on ${typeNamed}: ${run} ${ms} ms, bound ${bound_ms} ms${pass === undefined ? "" : ` (pass ${pass})`}`
    )
  );
  if (!collected.control.over_gate) {
    over.push(
      `CARRY-TIMING ${collected.control.name} is not over its case's gate on ${typeNamed}: median ${collected.control.median_ms} ms, gate ${collected.gate_ms} ms`
    );
  }
  const c04d =
    paired === undefined
      ? {}
      : {
          baseline: paired.provenance,
          c04d7c22_times_ms: Object.fromEntries(
            CASE_NAMES.map((name, at) => [name, c04dRuns.map((runs) => runs[at].times.map(round))])
          ),
        };
  const { browser, machine } = head[0];
  const node = {
    arch: pod.arch,
    cores: machine.hardwareConcurrency,
    cpu_limit_millicores: Number(pod.cpuLimit),
    cpu_request_millicores: Number(pod.cpuRequest),
    name: pod.node,
    type,
    type_verified: verified,
  };
  const line = { browser, ...machine, cases, collected, ...c04d, node, passes: order };
  return {
    code: over.length > 0 ? 1 : 0,
    stderr: over,
    stdout: [`CARRY-TIMING ${JSON.stringify(line)}`],
  };
}

/** What the main block reads of the host it runs on: its environment, the architecture of this
 *  process, a file's text, undefined where it cannot be read, the machine type the metadata
 *  server names (`metadataMachineType`), and how a pass of the page at a path is timed
 *  (`inChromium`). */
export interface Host {
  readonly env: Readonly<Record<string, string | undefined>>;
  readonly arch: string;
  readonly readFile: (path: string) => string | undefined;
  readonly machineType: () => Promise<string | undefined>;
  readonly measure: (page: string) => () => Promise<Measurement>;
}

/** The pod and measurers the main block hands `run`: the node's name and the CPU request and
 *  limit from `CARRY_TIMING_NODE`, `CARRY_TIMING_CPU_REQUEST` and `CARRY_TIMING_CPU_LIMIT`, the
 *  cgroup's CPU limit from `host`'s files, the head's page, and as c04d7c22's page the file
 *  `CARRY_TIMING_BASELINE` names, to be checked at `C04D_COMMIT` in `host`'s environment, none
 *  where the variable is unset or empty. */
export function podAndMeasurers(host: Host): { readonly pod: Pod; readonly measure: Measurers } {
  const { env } = host;
  const page = env.CARRY_TIMING_BASELINE;
  return {
    measure: {
      baseline: page ? { commit: C04D_COMMIT, env, measure: host.measure, page } : undefined,
      head: host.measure(CARRY_TIMING_PAGE),
    },
    pod: {
      arch: host.arch,
      cgroupCpuLimit: () => cgroupCpuLimit(host.readFile),
      cpuLimit: env.CARRY_TIMING_CPU_LIMIT,
      cpuRequest: env.CARRY_TIMING_CPU_REQUEST,
      machineType: host.machineType,
      node: env.CARRY_TIMING_NODE ?? "",
    },
  };
}

/** A pass of the page at `page` in headless Chromium: every case of `CASES` timed in one page of
 *  a fresh browser, with the calls, order and counts of c04d7c22's tool, then the collected-answer
 *  case and its control where the page has them. It bundles the page at its first pass. */
function inChromium(page: string): () => Promise<Measurement> {
  let script: Promise<string> | undefined;
  return async () => {
    // Bun.build rejects, with the bundler's messages, where the page does not bundle. It defines
    // NODE_ENV as the app's build does: a module that reads it would find no `process` in a
    // browser. The bundle is an IIFE, since the page adds it as a classic script.
    script ??= Bun.build({
      define: { "process.env.NODE_ENV": JSON.stringify("production") },
      entrypoints: [page],
      format: "iife",
      target: "browser",
    }).then((build) => build.outputs[0].text());
    const content = await script;
    const browser = await chromium.launch();
    const pass = new Map<string, Measured>();
    try {
      const tab = await browser.newPage();
      await tab.addScriptTag({ content });
      for (const { alignment, m, n, name } of ALIGNMENTS) {
        // One answer is the row: the page times every run inside the call and keeps nothing after.
        const times = await tab.evaluate(
          (input) => {
            const { carryTiming } = globalThis as unknown as CarryTimingPage;
            return carryTiming[input.alignment](input.m, input.n, input.runs);
          },
          { alignment, m, n, runs: ALIGNMENT_RUNS }
        );
        pass.set(name, { sizes: { entries: (m + 1) * (n + 1), target: n, unit: m }, times });
      }
      const letters = EVIDENCE_LETTERS;
      const evidenceSizes = {
        embedding_entries: (letters + 1) * (letters + 1),
        entries: letters * (letters + 1),
        members: letters,
        target: letters,
        unit: letters - 1,
      };
      const embedding = await tab.evaluate(
        (input) => {
          const { carryTiming } = globalThis as unknown as CarryTimingPage;
          return carryTiming.embedding(input.letters, input.runs);
        },
        { letters, runs: ALIGNMENT_RUNS }
      );
      pass.set(EMBEDDING_NAME, { sizes: evidenceSizes, times: embedding });
      const evidence = await tab.evaluate(
        (input) => {
          const { carryTiming } = globalThis as unknown as CarryTimingPage;
          return carryTiming.evidence(input.letters, input.runs);
        },
        { letters, runs: PLAN_RUNS }
      );
      pass.set(EVIDENCE_NAME, { sizes: evidenceSizes, times: evidence });
      for (const { authored, name } of FALLBACKS) {
        // One answer is the row: the page times every run inside the call and keeps nothing after.
        const { times, tokens } = await tab.evaluate(
          (input) => {
            const { carryTiming } = globalThis as unknown as CarryTimingPage;
            return carryTiming.fallback(input.characters, input.runs, input.authored);
          },
          { authored, characters: FALLBACK_CHARACTERS, runs: PLAN_RUNS }
        );
        const sizes = {
          ...(authored === undefined ? {} : { authored }),
          characters: FALLBACK_CHARACTERS,
          target: tokens[1],
          unit: tokens[0],
        };
        pass.set(name, { sizes, times });
      }
      // c04d7c22's page has no collected-answer case; the head's page always has it.
      const hasCollected = await tab.evaluate(
        () => "collected" in (globalThis as unknown as CarryTimingPage).carryTiming
      );
      const timeCollected = (runs: number, perToken: boolean) =>
        tab.evaluate(
          (input) => {
            const { carryTiming } = globalThis as unknown as CarryTimingPage;
            return carryTiming.collected(input.structs, input.letters, input.runs, input.perToken);
          },
          { letters: COLLECTED_LETTERS, perToken, runs, structs: COLLECTED_STRUCTS }
        );
      const collected = hasCollected
        ? {
            case: await timeCollected(ALIGNMENT_RUNS, false),
            control: await timeCollected(CONTROL_RUNS, true),
          }
        : undefined;
      const machine = await tab.evaluate(() => ({
        hardwareConcurrency: navigator.hardwareConcurrency,
        userAgent: navigator.userAgent,
      }));
      return {
        browser: `chromium ${browser.version()}`,
        ...(collected === undefined ? {} : { collected }),
        machine,
        pass,
      };
    } finally {
      await browser.close();
    }
  };
}

if (import.meta.main) {
  const { measure, pod } = podAndMeasurers({
    arch: process.arch,
    env: process.env,
    machineType: () => metadataMachineType(),
    measure: inChromium,
    readFile: (path) => {
      try {
        return readFileSync(path, "utf8");
      } catch {
        return undefined;
      }
    },
  });
  const { code, stderr, stdout } = await run(pod, measure);
  for (const line of stdout) console.log(line);
  for (const line of stderr) console.error(line);
  process.exit(code);
}
