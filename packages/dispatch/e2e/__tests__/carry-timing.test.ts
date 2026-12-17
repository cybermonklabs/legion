import { expect, test } from "bun:test";
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";

import {
  ALIGNMENT_GATE_MS,
  ALIGNMENT_RUNS,
  caseTiming,
  FALLBACK_GATE_MS,
  FALLBACK_RUNS,
} from "../tools/carry-timing";

/** `count` runs that each take `ms`. */
function runs(count: number, ms: number): number[] {
  return Array.from({ length: count }, () => ms);
}

/** Which of the median and the slowest run of `times` is over its bound under `gate`. */
function over(gate: number, times: readonly number[]): readonly string[] {
  return caseTiming("case", {}, gate, times).over;
}

/** Each case kind's gate and its count of timed runs. */
const KINDS = [
  [ALIGNMENT_GATE_MS, ALIGNMENT_RUNS],
  [FALLBACK_GATE_MS, FALLBACK_RUNS],
] as const;

test("each alignment case times 15 runs after one it does not time, and the fallback times each of its 7 runs, Verification v38's counts", async () => {
  const page = (await import(CARRY_TIMING_PAGE)) as {
    timed: (runs: number, work: () => number) => { readonly times: readonly number[] };
  };
  let calls = 0;
  expect(page.timed(ALIGNMENT_RUNS, () => ++calls).times).toHaveLength(15);
  expect(calls).toBe(16);
  const { carryTiming } = globalThis as unknown as CarryTimingPage;
  expect(carryTiming.full(9, 9, ALIGNMENT_RUNS)).toHaveLength(15);
  // Enough characters that the band's first width needs more cells than the bound: each run takes the fallback.
  expect(carryTiming.fallback(120_000, FALLBACK_RUNS).times).toHaveLength(7);
});

test("a case whose median is at its gate and whose slowest run is at 1.5 times it passes, and a hundredth of a millisecond over either fails that bound alone", () => {
  for (const [gate, count] of KINDS) {
    expect(over(gate, [...runs(count - 1, gate), gate * 1.5])).toEqual([]);
    expect(over(gate, [...runs(count - 1, gate + 0.01), gate * 1.5])).toEqual(["median"]);
    expect(over(gate, [...runs(count - 1, gate), gate * 1.5 + 0.01])).toEqual(["slowest"]);
  }
});

test("a wait of the gate's size on every run fails the median, and a wait of 1.5 times it on one run fails the slowest alone", () => {
  for (const [gate, count] of KINDS) {
    const typical = gate * 0.6;
    expect(over(gate, runs(count, typical + gate))).toContain("median");
    const slowed = runs(count, typical);
    slowed[1] += gate * 1.5;
    expect(over(gate, slowed)).toEqual(["slowest"]);
  }
});

test("the median is the middle run of an odd count, whatever order the runs came in, so fewer than half of the runs slowed leave it alone", () => {
  for (const [gate, count] of KINDS) {
    const times = runs(count, gate / 2);
    for (let slowed = 0; slowed < (count - 1) / 2; slowed++) times[slowed] = gate * 1.4;
    const timing = caseTiming("case", {}, gate, times);
    expect(timing.median_ms).toBe(gate / 2);
    expect(timing.over).toEqual([]);
    times[(count - 1) / 2] = gate * 1.4;
    expect(caseTiming("case", {}, gate, times).over).toEqual(["median"]);
  }
});
