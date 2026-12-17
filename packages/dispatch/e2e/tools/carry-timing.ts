/** `bun e2e/tools/carry-timing.ts`, from packages/dispatch: the structural carry's timing rows,
 *  read in headless Chromium.
 *
 *  It times one full alignment at the alignment's size bound (999 by 999 and 9 by 99,999 tokens,
 *  1,000,000 entries each) and the band's attempts up to its cell limit on two independent random
 *  texts (1,000 by 1,000 and 600 by 1,800 tokens), each 15 times after one run it does not time,
 *  and the fallback's whole `planCarry` on a 1,048,000-character item, the largest element a
 *  server write makes, 7 times. The page side is `CARRY_TIMING_PAGE` of
 *  `@legion/proof-editor/testing`, which this bundles in memory with `Bun.build`.
 *
 *  Who runs it: a builds-linux Job of the class its gates are set for (gVisor, 4 CPUs requested
 *  and 8 as the limit, 8 GiB, the Chromium of `@playwright/test` 1.64, 156.0.8078.4). Never CI or
 *  an issue pod: the load other work puts on those machines would read as the carry's.
 *
 *  It prints one line, `CARRY-TIMING <json>`: each case with its sizes, each run's time, the
 *  median and the slowest, in milliseconds, and its gate; the browser and its version;
 *  `navigator.hardwareConcurrency`; and the user agent. It exits 1, naming on stderr each case
 *  whose median is over its gate (50 ms for each alignment and band case, 1,000 ms for the
 *  fallback) or whose slowest run is over 1.5 times it, and 0 otherwise. A page that throws, as
 *  it does for a case that did not run as the row needs, fails the run before the line. It writes
 *  nothing.
 */
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";
import { chromium } from "@playwright/test";

/** The alignment cases, each the unit's tokens and the target's. */
const ALIGNMENTS = [
  { alignment: "full", m: 999, n: 999 },
  { alignment: "full", m: 9, n: 99_999 },
  { alignment: "band", m: 1_000, n: 1_000 },
  { alignment: "band", m: 600, n: 1_800 },
] as const;
/** The timed runs of each alignment case, each after one run it does not time, and of the
 *  fallback, which times every run: odd counts, so the middle run is the median. */
export const ALIGNMENT_RUNS = 15;

const FALLBACK_CHARACTERS = 1_048_000;
export const FALLBACK_RUNS = 7;

/** The most a case's median run may take, in milliseconds: the carry's own speed. */
export const ALIGNMENT_GATE_MS = 50;
export const FALLBACK_GATE_MS = 1_000;

/** The most a case's slowest run may take, as a multiple of its gate: a few runs that other load
 *  on the node slowed pass while the median holds, and none of them may pass 1.5 times the gate. */
const SLOWEST_PER_GATE = 1.5;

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

if (import.meta.main) {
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
  const cases: CaseTiming[] = [];
  try {
    const page = await browser.newPage();
    await page.addScriptTag({ content: script });
    for (const { alignment, m, n } of ALIGNMENTS) {
      // One answer is the row: the page times every run inside this call and keeps nothing after.
      const times = await page.evaluate(
        (input) => {
          const { carryTiming } = globalThis as unknown as CarryTimingPage;
          return carryTiming[input.alignment](input.m, input.n, input.runs);
        },
        { alignment, m, n, runs: ALIGNMENT_RUNS }
      );
      const sizes = { entries: (m + 1) * (n + 1), target: n, unit: m };
      cases.push(caseTiming(`${alignment} ${m} by ${n}`, sizes, ALIGNMENT_GATE_MS, times));
    }
    // One answer is the row: the page times every run inside this call and keeps nothing after.
    const { times, tokens } = await page.evaluate(
      (input) => {
        const { carryTiming } = globalThis as unknown as CarryTimingPage;
        return carryTiming.fallback(input.characters, input.runs);
      },
      { characters: FALLBACK_CHARACTERS, runs: FALLBACK_RUNS }
    );
    const sizes = { characters: FALLBACK_CHARACTERS, target: tokens[1], unit: tokens[0] };
    cases.push(caseTiming("fallback", sizes, FALLBACK_GATE_MS, times));
    const machine = await page.evaluate(() => ({
      hardwareConcurrency: navigator.hardwareConcurrency,
      userAgent: navigator.userAgent,
    }));
    const line = { browser: `chromium ${browser.version()}`, ...machine, cases };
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
