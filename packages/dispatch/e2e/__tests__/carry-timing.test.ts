import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";

import {
  ALIGNMENT_GATE_MS,
  ALIGNMENT_RUNS,
  BASE_NODE_TYPE,
  C2D_CASE_RATIOS,
  C2D_GATE_SCALE,
  C2D_NODE_TYPE,
  CASE_NAMES,
  CASES,
  caseRatios,
  caseTiming,
  judgeCases,
  nodeGates,
  nodeType,
  PLAN_GATE_MS,
  PLAN_RUNS,
} from "../tools/carry-timing";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** The names of an e2-standard-32, an e2-highmem-16, a c2d-highcpu and a c2d-highmem node of the
 *  spot class, as timing Jobs of builds-linux found them. */
const STANDARD_NODE = "gk3-theorem-us-centr-nap-e2-standard--cc3d006f-bdhv";
const HIGHMEM_NODE = "gk3-theorem-us-centr-nap-e2-highmem-1-b2ec49ea-vhnr";
const C2D_NODE = "gk3-theorem-us-centr-nap-c2d-highcpu--d2cd9152-wbzj";
const C2D_HIGHMEM_NODE = "gk3-theorem-us-centr-nap-c2d-highmem--72a84cd3-z84v";

/** `count` runs that each take `ms`. */
function runs(count: number, ms: number): number[] {
  return Array.from({ length: count }, () => ms);
}

/** Which of the median and the slowest run of `times` is over its bound under `gate`. */
function over(gate: number, times: readonly number[]): readonly string[] {
  return caseTiming("case", {}, gate, times).over.map(({ run }) => run);
}

/** The page's cases, which its import puts on `globalThis`. */
async function carryTiming(): Promise<CarryTimingPage["carryTiming"]> {
  await import(CARRY_TIMING_PAGE);
  return (globalThis as unknown as CarryTimingPage).carryTiming;
}

/** Each case kind's gate and its count of timed runs, with Verification v38's bounds for its median
 *  and its slowest run, written out so that the rows hold the tool to them. */
const KINDS = [
  [ALIGNMENT_GATE_MS, ALIGNMENT_RUNS, 50, 75],
  [PLAN_GATE_MS, PLAN_RUNS, 1_000, 1_500],
] as const;

test("a node of a node pool GKE made names its machine family and series, e2-standard and c2d-highcpu the types the tool times on, and any other name names none", () => {
  expect(nodeType(STANDARD_NODE)).toBe(BASE_NODE_TYPE);
  expect(nodeType(C2D_NODE)).toBe(C2D_NODE_TYPE);
  expect(nodeType(HIGHMEM_NODE)).toBe("e2-highmem");
  expect(nodeType("gke-theorem-us-central1-default-pool-1a2b3c4d-x7k2")).toBeUndefined();
  expect(nodeType("")).toBeUndefined();
});

test("on e2-standard the gates are the base gates, on c2d-highcpu each is the base gate times C2D_GATE_SCALE, and any other type has no gates", () => {
  const gates = (scale: number) => ({
    alignment_gate_ms: ALIGNMENT_GATE_MS * scale,
    c2d_case_ratios: C2D_CASE_RATIOS,
    c2d_scale: C2D_GATE_SCALE,
    plan_gate_ms: PLAN_GATE_MS * scale,
    scale,
    slowest_per_gate: 1.5,
  });
  expect(nodeGates(BASE_NODE_TYPE)).toEqual(gates(1));
  expect(nodeGates(C2D_NODE_TYPE)).toEqual(gates(C2D_GATE_SCALE));
  for (const type of ["e2-highmem", "c2d-highmem", "c2d-standar", undefined]) {
    expect(nodeGates(type)).toBeUndefined();
  }
});

test("the ratios are keyed by exactly the cases the tool times, the scale is no larger than any of them, is one of them and is below 1, and a ratio table that misses a case or names none is refused", () => {
  expect(new Set(CASE_NAMES).size).toBe(CASE_NAMES.length);
  expect(Object.keys(C2D_CASE_RATIOS)).toEqual([...CASE_NAMES]);
  for (const ratio of Object.values(C2D_CASE_RATIOS)) {
    expect(C2D_GATE_SCALE).toBeLessThanOrEqual(ratio);
  }
  expect(Object.values(C2D_CASE_RATIOS)).toContain(C2D_GATE_SCALE);
  expect(C2D_GATE_SCALE).toBeLessThan(1);
  const missing = Object.fromEntries(Object.entries(C2D_CASE_RATIOS).slice(1));
  expect(() => caseRatios(missing)).toThrow(`no ratio for ${JSON.stringify([CASE_NAMES[0]])}`);
  expect(() => caseRatios({ ...C2D_CASE_RATIOS, "no such case": 1 })).toThrow(
    'no case for ["no such case"]'
  );
});

test("each case the tool times is judged against its kind of gate on the node: the four alignment and band cases and the embedding the alignment's, the three whole planCarry cases the plan's, each times 1 on e2-standard and C2D_GATE_SCALE on c2d-highcpu", () => {
  expect(CASES.map(({ gate }) => gate)).toEqual([
    ...Array(5).fill("alignment"),
    ...Array(3).fill("plan"),
  ]);
  const measured = new Map(CASE_NAMES.map((name) => [name, { sizes: {}, times: [1, 2, 3] }]));
  for (const [type, scale] of [
    [BASE_NODE_TYPE, 1],
    [C2D_NODE_TYPE, C2D_GATE_SCALE],
  ] as const) {
    const gates = nodeGates(type);
    if (gates === undefined) throw new Error(`no gates on ${type}`);
    const judged = judgeCases(gates, measured);
    expect(judged.map(({ name }) => name)).toEqual([...CASE_NAMES]);
    for (const [at, { gate }] of CASES.entries()) {
      const base = gate === "alignment" ? ALIGNMENT_GATE_MS : PLAN_GATE_MS;
      expect(judged[at].gate_ms).toBe(base * scale);
      expect(judged[at].slowest_gate_ms).toBe(base * scale * 1.5);
    }
    expect(() => judgeCases(gates, new Map())).toThrow(`${CASE_NAMES[0]}: not measured`);
  }
});

test(
  "on a node of another type, or with no node name, the tool times nothing: it says it did not run and exits 2",
  async () => {
    for (const [node, type] of [
      [HIGHMEM_NODE, "e2-highmem"],
      [C2D_HIGHMEM_NODE, "c2d-highmem"],
      [undefined, "unknown"],
    ] as const) {
      const { code, stderr, stdout } = await runBounded({
        argv: ["bun", "e2e/tools/carry-timing.ts"],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME ?? "",
          PATH: process.env.PATH ?? "",
          ...(node === undefined ? {} : { CARRY_TIMING_NODE: node }),
        },
        from: import.meta.url,
      });
      expect({ code, stderr, stdout }).toEqual({
        code: 2,
        stderr: `CARRY-TIMING not run: node "${node ?? ""}" is of type ${type}, not e2-standard or c2d-highcpu\n`,
        stdout: "",
      });
    }
  },
  rowLimit("short", "short")
);

test("each alignment case and the embedding time 15 runs after one they do not time, and each whole planCarry times each of its 7 runs, Verification v38's counts", async () => {
  const page = (await import(CARRY_TIMING_PAGE)) as {
    timed: (runs: number, work: () => number) => { readonly times: readonly number[] };
  };
  let calls = 0;
  expect(page.timed(ALIGNMENT_RUNS, () => ++calls).times).toHaveLength(15);
  expect(calls).toBe(16);
  const cases = await carryTiming();
  expect(cases.full(9, 9, ALIGNMENT_RUNS)).toHaveLength(15);
  expect(cases.embedding(99, ALIGNMENT_RUNS)).toHaveLength(15);
  expect(cases.evidence(99, PLAN_RUNS)).toHaveLength(7);
  // Enough characters that the band's first width needs more cells than the bound: each run takes the fallback.
  expect(cases.fallback(120_000, PLAN_RUNS).times).toHaveLength(7);
  expect(cases.fallback(120_000, PLAN_RUNS, 10).times).toHaveLength(7);
});

test("the cases of the evidence path refuse an item whose embedding's table is above the bound, where explainLogged decides without one", async () => {
  const cases = await carryTiming();
  expect(() => cases.embedding(1_000, 1)).toThrow("1000 by 1000 members is above the bound");
  expect(() => cases.evidence(1_000, 1)).toThrow("1000 by 1000 members is above the bound");
});

test("a case whose median is at its bound and whose slowest run is at its bound passes, 50 and 75 ms for an alignment or embedding case and 1 and 1.5 s for a whole planCarry, and a hundredth of a millisecond over either fails that bound alone", () => {
  for (const [gate, count, median, slowest] of KINDS) {
    expect(over(gate, [...runs(count - 1, median), slowest])).toEqual([]);
    expect(over(gate, [...runs(count - 1, median + 0.01), slowest])).toEqual(["median"]);
    expect(over(gate, [...runs(count - 1, median), slowest + 0.01])).toEqual(["slowest"]);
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
    // Every odd index is slowed: fewer than half of the runs, the middle index among them.
    const times = runs(count, gate / 2).map((time, index) => (index % 2 === 1 ? gate * 1.4 : time));
    const timing = caseTiming("case", {}, gate, times);
    expect(timing.median_ms).toBe(gate / 2);
    expect(timing.over).toEqual([]);
    times[0] = gate * 1.4;
    expect(over(gate, times)).toEqual(["median"]);
  }
});

test("a statistic over its bound keeps its time unrounded, and a case of an even or no count of runs is refused", () => {
  expect(caseTiming("case", {}, 50, [10, 50.004, 60]).over).toEqual([
    { bound_ms: 50, ms: 50.004, run: "median" },
  ]);
  expect(() => caseTiming("case", {}, 50, [])).toThrow("not an odd count");
  expect(() => caseTiming("case", {}, 50, [10, 20])).toThrow("not an odd count");
});
