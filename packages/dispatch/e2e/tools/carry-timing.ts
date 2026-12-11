/** `bun e2e/tools/carry-timing.ts`, from packages/dispatch: the structural carry's timing rows,
 *  read in headless Chromium.
 *
 *  It times one full alignment at the alignment's size bound (999 by 999 and 9 by 99,999 tokens,
 *  1,000,000 entries each) and the band's attempts up to its cell limit on two independent random
 *  texts (1,000 by 1,000 and 600 by 1,800 tokens), each 15 times after one run it does not time,
 *  and the fallback's whole `planCarry` on a 1,048,000-character item, the largest element a
 *  server write makes, 7 times. The page side is proof-editor's `tests/carry-timing-page.ts`. This
 *  names it by its path alone and bundles it in memory with `Bun.build`, so this program reads none
 *  of the editor's sources.
 *
 *  Who runs it: a builds-linux Job of the class its gates are set for (gVisor, 4 CPUs requested
 *  and 8 as the limit, 8 GiB, the Chromium of `@playwright/test` 1.64, 156.0.8078.4). Never CI or
 *  an issue pod: the load other work puts on those machines would read as the carry's.
 *
 *  It prints one line, `CARRY-TIMING <json>`: each case with its sizes, each run's time, the
 *  median and the slowest, in milliseconds, and its gate; the browser and its version;
 *  `navigator.hardwareConcurrency`; and the user agent. It exits 1, naming on stderr each case
 *  whose slowest run is over its gate (50 ms for each alignment case, 1,000 ms for the fallback),
 *  and 0 otherwise. A page that throws, as it does for a case that did not run as the row needs,
 *  fails the run before the line. It writes nothing.
 */
import { join } from "node:path";
import { chromium } from "@playwright/test";

/**
 * What the page side puts on `globalThis`: each function answers each timed run's time in
 * milliseconds. The page is bundled from its path, so this restates its shape and imports nothing.
 */
interface CarryTimingPage {
  readonly carryTiming: {
    full(m: number, n: number, runs: number): number[];
    band(m: number, n: number, runs: number): number[];
    fallback(characters: number, runs: number): { tokens: [number, number]; times: number[] };
  };
}

const PAGE_ENTRY = join(import.meta.dir, "../../../proof-editor/tests/carry-timing-page.ts");

/** The alignment cases, each the unit's tokens and the target's. */
const ALIGNMENTS = [
  { alignment: "full", m: 999, n: 999 },
  { alignment: "full", m: 9, n: 99_999 },
  { alignment: "band", m: 1_000, n: 1_000 },
  { alignment: "band", m: 600, n: 1_800 },
] as const;
const ALIGNMENT_RUNS = 15;
const ALIGNMENT_GATE_MS = 50;

const FALLBACK_CHARACTERS = 1_048_000;
const FALLBACK_RUNS = 7;
const FALLBACK_GATE_MS = 1_000;

/** One case as the line records it, its times to a hundredth of a millisecond. */
interface CaseTiming {
  readonly name: string;
  readonly sizes: Readonly<Record<string, number>>;
  readonly times_ms: readonly number[];
  readonly median_ms: number;
  readonly slowest_ms: number;
  readonly gate_ms: number;
  /** Whether the slowest run, unrounded, is over the gate. */
  readonly over: boolean;
}

function caseTiming(
  name: string,
  sizes: Readonly<Record<string, number>>,
  gate: number,
  times: readonly number[]
): CaseTiming {
  const round = (time: number) => Math.round(time * 100) / 100;
  const sorted = [...times].sort((a, b) => a - b);
  const slowest = sorted[sorted.length - 1];
  return {
    gate_ms: gate,
    median_ms: round(sorted[Math.floor(sorted.length / 2)]),
    name,
    over: slowest > gate,
    sizes,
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
    entrypoints: [PAGE_ENTRY],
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
  const over = cases.filter((timing) => timing.over);
  for (const { gate_ms, name, slowest_ms } of over) {
    console.error(
      `CARRY-TIMING ${name} is over its gate: slowest ${slowest_ms} ms, gate ${gate_ms} ms`
    );
  }
  process.exit(over.length > 0 ? 1 : 0);
}
