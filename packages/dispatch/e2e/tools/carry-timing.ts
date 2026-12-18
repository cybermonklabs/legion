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
 *  and 8 as the limit, 8 GiB, an e2-standard node, the Chromium of `@playwright/test` 1.64,
 *  156.0.8078.4), or the same Job on a c2d-highcpu node, where every gate is scaled by
 *  `C2D_GATE_SCALE`. Never CI or an issue pod: the load other work puts on those machines would
 *  read as the carry's. The Job hands its pod's node name in as `CARRY_TIMING_NODE`, from
 *  `spec.nodeName` through the downward API, since the spot class it runs in also makes other
 *  types of node and no node selector that admission takes tells them apart. On a node of another
 *  type, or with no name, it times nothing: it prints `CARRY-TIMING not run: …` on stderr and
 *  exits 2.
 *
 *  It prints one line, `CARRY-TIMING <json>`: each case with its sizes, each run's time, the
 *  median and the slowest, in milliseconds, and its gates; the node's name and type; the gates it
 *  used (`gates`: the node's scale, c2d-highcpu's scale and case ratios, and the scaled gates); the
 *  browser and its version; `navigator.hardwareConcurrency`; and the user agent. It exits 1,
 *  naming on stderr each case whose median is over its gate (50 ms for each alignment, band and
 *  embedding case, 1,000 ms for each whole `planCarry`, each times the node's scale) or whose
 *  slowest run is over 1.5 times it, and 0 otherwise. A page that throws, as it does for a case
 *  that did not run as the row needs, fails the run before the line. It writes nothing.
 */
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";
import { chromium } from "@playwright/test";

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

/** The most a case's median run may take, in milliseconds: the carry's own speed. */
export const ALIGNMENT_GATE_MS = 50;
export const PLAN_GATE_MS = 1_000;

/** The most a case's slowest run may take, as a multiple of its gate: a few runs that other load
 *  on the node slowed pass while the median holds, and none of them may pass 1.5 times the gate. */
const SLOWEST_PER_GATE = 1.5;

/** The node type the gates are set for, as `nodeType` reads it. */
export const BASE_NODE_TYPE = "e2-standard";
/** The other node type the tool times on, with every gate scaled by `C2D_GATE_SCALE`. */
export const C2D_NODE_TYPE = "c2d-highcpu";

/** `measured`, a ratio for each case, in the order of `CASE_NAMES`; it throws where a case has no
 *  ratio or a ratio names no case, since the smallest ratio is the scale of every gate and a case
 *  left out of it could have a gate wider than its own ratio allows. */
export function caseRatios(measured: Readonly<Record<string, number>>): Record<string, number> {
  const missing = CASE_NAMES.filter((name) => !Object.hasOwn(measured, name));
  const unknown = Object.keys(measured).filter((name) => !CASE_NAMES.includes(name));
  if (missing.length > 0 || unknown.length > 0) {
    throw new Error(
      `C2D_CASE_RATIOS: no ratio for ${JSON.stringify(missing)}, no case for ${JSON.stringify(unknown)}`
    );
  }
  return Object.fromEntries(CASE_NAMES.map((name) => [name, measured[name]]));
}

/** Each case's median on a c2d-highcpu node over its median on an e2-standard node, all measured
 *  with c04d7c22's pages in builds-linux Jobs of this class: on c2d-highcpu every case in Job
 *  l3417-bt-ab-c2d-de60-4-hjxzx (3 alternating rounds on one node, 45 runs of each alignment,
 *  band and embedding case and 21 of each whole `planCarry`); on e2-standard the two fallbacks in
 *  Job l3417-bt-fallback-ab-s-1-9m9zp (21 alternating runs each on one node) and the other cases
 *  in Job l3417-bt-c04d-timing-1-2p8xd. The gates were set on e2-standard, which the spot class
 *  ranks last of its machine families and so seldom makes. */
export const C2D_CASE_RATIOS: Readonly<Record<string, number>> = caseRatios({
  "full 999 by 999": 13.3 / 21.1,
  "full 9 by 99999": 21.5 / 38.2,
  "band 1000 by 1000": 14.6 / 25.3,
  "band 600 by 1800": 10.1 / 17.1,
  "embedding 999 by 999": 14.1 / 23.1,
  "evidence 998 by 999": 46.8 / 80.6,
  fallback: 295.4 / 492.0,
  "fallback with 1000 authored letters": 450.7 / 479.5,
});

/** The one scale of every gate on c2d-highcpu, medians and slowest runs alike: the smallest case
 *  ratio, so that no case's gate is wider than its own measured ratio makes it. */
export const C2D_GATE_SCALE = Math.min(...Object.values(C2D_CASE_RATIOS));

/** The gates on a node of `type`, as the line records them, or undefined where the tool does not
 *  time. */
export function nodeGates(type: string | undefined) {
  const scale = type === BASE_NODE_TYPE ? 1 : type === C2D_NODE_TYPE ? C2D_GATE_SCALE : undefined;
  if (scale === undefined) return undefined;
  return {
    alignment_gate_ms: ALIGNMENT_GATE_MS * scale,
    c2d_case_ratios: C2D_CASE_RATIOS,
    c2d_scale: C2D_GATE_SCALE,
    plan_gate_ms: PLAN_GATE_MS * scale,
    scale,
    slowest_per_gate: SLOWEST_PER_GATE,
  };
}

/** The machine type a GKE node's name holds, as far as the name keeps it: GKE names a node of a
 *  node pool it made itself `gk3-<cluster>-nap-<machine type>-<hash>-<suffix>`, the machine type
 *  cut to fit, so its family and series stay whole (`e2-standard` of e2-standard-32) while its
 *  size may not. Undefined for any other name. */
export function nodeType(node: string): string | undefined {
  return /-nap-([a-z][a-z0-9]*-[a-z]+)-/.exec(node)?.[1];
}

/** A statistic of a case that is over its bound: the median or the slowest run, its time
 *  unrounded, and the bound. */
export interface Over {
  readonly run: "median" | "slowest";
  readonly ms: number;
  readonly bound_ms: number;
}

/** One case as the line records it, its times to a hundredth of a millisecond. */
export interface CaseTiming {
  readonly name: string;
  readonly sizes: Readonly<Record<string, number>>;
  readonly times_ms: readonly number[];
  readonly median_ms: number;
  readonly slowest_ms: number;
  readonly gate_ms: number;
  readonly slowest_gate_ms: number;
  readonly over: readonly Over[];
}

/** `times`, an odd count of runs, as the line records them, judged against `gate`. */
export function caseTiming(
  name: string,
  sizes: Readonly<Record<string, number>>,
  gate: number,
  times: readonly number[]
): CaseTiming {
  if (times.length % 2 === 0) {
    throw new Error(`${name}: ${times.length} runs, not an odd count with a middle run`);
  }
  const round = (time: number) => Math.round(time * 100) / 100;
  const sorted = [...times].sort((a, b) => a - b);
  const median = sorted[Math.floor(sorted.length / 2)];
  const slowest = sorted[sorted.length - 1];
  const slowestGate = gate * SLOWEST_PER_GATE;
  const over: Over[] = [];
  if (median > gate) over.push({ bound_ms: gate, ms: median, run: "median" });
  if (slowest > slowestGate) over.push({ bound_ms: slowestGate, ms: slowest, run: "slowest" });
  return {
    gate_ms: gate,
    median_ms: round(median),
    name,
    over,
    sizes,
    slowest_gate_ms: slowestGate,
    slowest_ms: round(slowest),
    times_ms: times.map(round),
  };
}

/** One case as the page measured it: its sizes and each timed run. */
export interface Measured {
  readonly sizes: Readonly<Record<string, number>>;
  readonly times: readonly number[];
}

/** Each case of `CASES`, in order, judged against its gate of `gates`. */
export function judgeCases(
  gates: { readonly alignment_gate_ms: number; readonly plan_gate_ms: number },
  measured: ReadonlyMap<string, Measured>
): CaseTiming[] {
  return CASES.map(({ gate, name }) => {
    const run = measured.get(name);
    if (run === undefined) throw new Error(`${name}: not measured`);
    const ms = gate === "alignment" ? gates.alignment_gate_ms : gates.plan_gate_ms;
    return caseTiming(name, run.sizes, ms, run.times);
  });
}

if (import.meta.main) {
  const nodeName = process.env.CARRY_TIMING_NODE ?? "";
  const node = { name: nodeName, type: nodeType(nodeName) ?? null };
  const gates = nodeGates(node.type ?? undefined);
  if (gates === undefined) {
    console.error(
      `CARRY-TIMING not run: node "${nodeName}" is of type ${node.type ?? "unknown"}, not ${BASE_NODE_TYPE} or ${C2D_NODE_TYPE}`
    );
    process.exit(2);
  }
  // Bun.build rejects, with the bundler's messages, where the page does not bundle. It defines
  // NODE_ENV as the app's build does: a module that reads it would find no `process` in a browser.
  // The bundle is an IIFE, since the page adds it as a classic script.
  const build = await Bun.build({
    define: { "process.env.NODE_ENV": JSON.stringify("production") },
    entrypoints: [CARRY_TIMING_PAGE],
    format: "iife",
    target: "browser",
  });
  const script = await build.outputs[0].text();
  const browser = await chromium.launch();
  const measured = new Map<string, Measured>();
  let cases: readonly CaseTiming[] = [];
  try {
    const page = await browser.newPage();
    await page.addScriptTag({ content: script });
    for (const { alignment, m, n, name } of ALIGNMENTS) {
      // One answer is the row: the page times every run inside the call and keeps nothing after.
      const times = await page.evaluate(
        (input) => {
          const { carryTiming } = globalThis as unknown as CarryTimingPage;
          return carryTiming[input.alignment](input.m, input.n, input.runs);
        },
        { alignment, m, n, runs: ALIGNMENT_RUNS }
      );
      measured.set(name, { sizes: { entries: (m + 1) * (n + 1), target: n, unit: m }, times });
    }
    const letters = EVIDENCE_LETTERS;
    const evidenceSizes = {
      embedding_entries: (letters + 1) * (letters + 1),
      entries: letters * (letters + 1),
      members: letters,
      target: letters,
      unit: letters - 1,
    };
    const embedding = await page.evaluate(
      (input) => {
        const { carryTiming } = globalThis as unknown as CarryTimingPage;
        return carryTiming.embedding(input.letters, input.runs);
      },
      { letters, runs: ALIGNMENT_RUNS }
    );
    measured.set(EMBEDDING_NAME, { sizes: evidenceSizes, times: embedding });
    const evidence = await page.evaluate(
      (input) => {
        const { carryTiming } = globalThis as unknown as CarryTimingPage;
        return carryTiming.evidence(input.letters, input.runs);
      },
      { letters, runs: PLAN_RUNS }
    );
    measured.set(EVIDENCE_NAME, { sizes: evidenceSizes, times: evidence });
    for (const { authored, name } of FALLBACKS) {
      // One answer is the row: the page times every run inside the call and keeps nothing after.
      const { times, tokens } = await page.evaluate(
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
      measured.set(name, { sizes, times });
    }
    cases = judgeCases(gates, measured);
    const machine = await page.evaluate(() => ({
      hardwareConcurrency: navigator.hardwareConcurrency,
      userAgent: navigator.userAgent,
    }));
    const line = { browser: `chromium ${browser.version()}`, ...machine, cases, gates, node };
    console.log(`CARRY-TIMING ${JSON.stringify(line)}`);
  } finally {
    await browser.close();
  }
  for (const timing of cases) {
    for (const { bound_ms, ms, run } of timing.over) {
      console.error(
        `CARRY-TIMING ${timing.name} is over its gate: ${run} ${ms} ms, bound ${bound_ms} ms`
      );
    }
  }
  process.exit(cases.some((timing) => timing.over.length > 0) ? 1 : 0);
}
