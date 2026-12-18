import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";

import {
  ALIGNMENT_GATE_MS,
  ALIGNMENT_RUNS,
  BASE_NODE_TYPE,
  C2D_NODE_TYPE,
  C04D_E2_MEDIANS,
  CASE_NAMES,
  CASES,
  caseRecord,
  E2_GATES,
  judge,
  type Measurement,
  nodeType,
  PASSES,
  type Pass,
  PLAN_GATE_MS,
  PLAN_RUNS,
  passMedians,
  RATIO_CAP,
  run,
  SLOWEST_PER_GATE,
} from "../tools/carry-timing";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** Names of an e2-standard-32, an e2-highmem-16, a c2d-highcpu and a c2d-highmem node, in the form
 *  GKE gives a node of a pool it made itself, with a placeholder cluster name. */
const STANDARD_NODE = "gk3-example-cluster-nap-e2-standard--0a1b2c3d-bdhv";
const HIGHMEM_NODE = "gk3-example-cluster-nap-e2-highmem-1-4e5f6a7b-vhnr";
const C2D_NODE = "gk3-example-cluster-nap-c2d-highcpu--8c9d0e1f-wbzj";
const C2D_HIGHMEM_NODE = "gk3-example-cluster-nap-c2d-highmem--2a3b4c5d-z84v";

/** `count` runs that each take `ms`. */
function runs(count: number, ms: number): number[] {
  return Array.from({ length: count }, () => ms);
}

/** A pass where each case's runs are what `timesOf` gives for its name and gate kind. */
function pass(timesOf: (name: string, gate: "alignment" | "plan") => readonly number[]): Pass {
  return new Map(CASES.map(({ gate, name }) => [name, { sizes: {}, times: timesOf(name, gate) }]));
}

/** A pass where every run of each case takes `ms(name)`, at the case's count of runs. */
function flat(ms: (name: string) => number): Pass {
  return pass((name, gate) => runs(gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS, ms(name)));
}

/** Every case's gate set to `gate`. */
function uniform(gate: number): Record<string, number> {
  return Object.fromEntries(CASE_NAMES.map((name) => [name, gate]));
}

/** Which of the first case's median and slowest run is over its bound on e2-standard, where every
 *  case's gate is `gate` and its runs are `times`. */
function over(gate: number, times: readonly number[]): readonly string[] {
  const [first] = judge({
    baseline: undefined,
    c04dE2: C04D_E2_MEDIANS,
    cap: RATIO_CAP,
    e2Gates: uniform(gate),
    head: [pass(() => times)],
  });
  return first.over.map(({ run }) => run);
}

/** A ratio of its own for each case, so that one scale for every case reads wrong, each below two
 *  thirds, so that a run at the e2 gates is over both scaled gates. */
function factor(name: string): number {
  return 0.3 + 0.04 * CASE_NAMES.indexOf(name);
}

/** The median gate the rule gives a case: its e2 gate times c04d7c22's median over its e2
 *  median, capped at 1, in the tool's own order of operations so the figures compare exactly. */
function medianGate(name: string, c04d: number): number {
  return E2_GATES[name] * Math.min(1, c04d / C04D_E2_MEDIANS[name]);
}

/** The slowest gate the rule gives a pass of a case from c04d7c22's median in that pass. */
function slowestGate(name: string, c04d: number): number {
  return E2_GATES[name] * SLOWEST_PER_GATE * Math.min(1, c04d / C04D_E2_MEDIANS[name]);
}

/** The page's cases, which its import puts on `globalThis`. */
async function carryTiming(): Promise<CarryTimingPage["carryTiming"]> {
  await import(CARRY_TIMING_PAGE);
  return (globalThis as unknown as CarryTimingPage).carryTiming;
}

/** Each case kind's gate and its count of timed runs, with Verification's bounds for its median
 *  and its slowest run, written out so that the rows hold the tool to them. */
const KINDS = [
  [ALIGNMENT_GATE_MS, ALIGNMENT_RUNS, 50, 75],
  [PLAN_GATE_MS, PLAN_RUNS, 1_000, 1_500],
] as const;

/** A measurer of `passes`, one each call, counting its calls. */
function measurer(passes: (call: number) => Pass) {
  const calls = { count: 0 };
  const measure = async (): Promise<Measurement> => ({
    browser: "chromium 0",
    machine: { hardwareConcurrency: 4 },
    pass: passes(calls.count++),
  });
  return { calls, measure };
}

/** The line a run printed. */
function lineOf(stdout: readonly string[]) {
  expect(stdout).toHaveLength(1);
  return JSON.parse(stdout[0].replace(/^CARRY-TIMING /, ""));
}

test("a node of a node pool GKE made names its machine family and series, e2-standard and c2d-highcpu the types the tool times on, and any other name names none", () => {
  expect(nodeType(STANDARD_NODE)).toBe(BASE_NODE_TYPE);
  expect(nodeType(C2D_NODE)).toBe(C2D_NODE_TYPE);
  expect(nodeType(HIGHMEM_NODE)).toBe("e2-highmem");
  expect(nodeType("gke-example-cluster-default-pool-1a2b3c4d-x7k2")).toBeUndefined();
  expect(nodeType("")).toBeUndefined();
});

test("the case names are distinct, the e2 gates are Verification's for each case kind, and a table of figures that misses a case, names none or holds one that is not a positive number is refused", () => {
  expect(new Set(CASE_NAMES).size).toBe(CASE_NAMES.length);
  expect(CASES.map(({ name }) => E2_GATES[name])).toEqual([
    50, 50, 50, 50, 50, 1_000, 1_000, 1_000,
  ]);
  const { "full 999 by 999": _, ...missing } = C04D_E2_MEDIANS;
  expect(() => caseRecord("table", missing)).toThrow(
    'table: no figure for ["full 999 by 999"], no case for []'
  );
  expect(() => caseRecord("table", { ...C04D_E2_MEDIANS, "no such case": 1 })).toThrow(
    'table: no figure for [], no case for ["no such case"]'
  );
  for (const bad of [0, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    expect(() => caseRecord("table", { ...C04D_E2_MEDIANS, fallback: bad })).toThrow(
      'table: no positive figure for ["fallback"]'
    );
  }
});

test("on e2-standard each case is held to Verification's gates unscaled: its median to 50 ms for an alignment, band or embedding case and 1,000 ms for a whole planCarry, its slowest run to 1.5 times that", () => {
  const judged = (extra: number) =>
    judge({
      baseline: undefined,
      c04dE2: C04D_E2_MEDIANS,
      cap: RATIO_CAP,
      e2Gates: E2_GATES,
      head: [flat((name) => E2_GATES[name] + extra)],
    });
  const at = judged(0);
  expect(at.map(({ gate_ms, ratio }) => [gate_ms, ratio])).toEqual(
    CASES.map(({ gate }) => [gate === "alignment" ? 50 : 1_000, 1])
  );
  expect(at.map(({ passes }) => passes.map(({ slowest_gate_ms }) => slowest_gate_ms))).toEqual(
    CASES.map(({ gate }) => [gate === "alignment" ? 75 : 1_500])
  );
  expect(at.flatMap(({ over }) => over)).toEqual([]);
  expect(at.every(({ c04d_median_ms }) => c04d_median_ms === null)).toBe(true);
  expect(judged(0.01).map(({ over }) => over.map(({ run }) => run))).toEqual(
    CASES.map(() => ["median"])
  );
});

test("on c2d-highcpu each case's median of its per-pass medians is held to its e2 gate times c04d7c22's median of its per-pass medians in that run over its e2-standard median, each case by its own ratio", () => {
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  const baseline = [1.1, 0.9, 1, 1.2, 0.8].map((load) =>
    Object.fromEntries(CASE_NAMES.map((name) => [name, c04d(name) * load]))
  );
  const judged = (extra: number) =>
    judge({
      baseline,
      c04dE2: C04D_E2_MEDIANS,
      cap: RATIO_CAP,
      e2Gates: E2_GATES,
      // The middle pass's median is at the gate; two passes are above it and two below.
      head: [1, 0, -1, 1, -1].map((step) =>
        flat((name) => medianGate(name, c04d(name)) + step + extra)
      ),
    });
  const at = judged(0);
  expect(at.map(({ c04d_median_ms, gate_ms, name }) => [name, c04d_median_ms, gate_ms])).toEqual(
    CASE_NAMES.map((name) => [name, c04d(name), medianGate(name, c04d(name))])
  );
  expect(new Set(at.map(({ ratio }) => ratio)).size).toBe(CASE_NAMES.length);
  expect(at.flatMap(({ over }) => over)).toEqual([]);
  expect(judged(0.01).map(({ over }) => over)).toEqual(
    CASE_NAMES.map((name) => [
      {
        bound_ms: medianGate(name, c04d(name)),
        ms: medianGate(name, c04d(name)) + 0.01,
        run: "median",
      },
    ])
  );
});

test("on c2d-highcpu each pass's slowest run is held to the e2 slowest gate times that pass's own ratio: a pass over its own gate fails the case though every other pass and the median pass, and a pass load slowed, which slowed c04d7c22 too, gets its wider gate", () => {
  const loads = [1, 0.8, 1, 1.4, 1];
  const baseline = loads.map((load) =>
    Object.fromEntries(CASE_NAMES.map((name) => [name, C04D_E2_MEDIANS[name] * 0.5 * load]))
  );
  const passGate = (name: string, p: number) => slowestGate(name, baseline[p][name]);
  const judged = (slowestOf: (name: string, p: number) => number) =>
    judge({
      baseline,
      c04dE2: C04D_E2_MEDIANS,
      cap: RATIO_CAP,
      e2Gates: E2_GATES,
      head: loads.map((_, p) =>
        pass((name, gate) => [
          ...runs((gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS) - 1, E2_GATES[name] * 0.3),
          slowestOf(name, p),
        ])
      ),
    });
  // Every pass at its own slowest gate, the loaded fourth above the gate the others have.
  const atOwn = judged(passGate);
  expect(atOwn.flatMap(({ over }) => over)).toEqual([]);
  expect(passGate(CASE_NAMES[0], 3)).toBeGreaterThan(passGate(CASE_NAMES[0], 0));
  // The light second pass a hundredth over its own gate, below the others'.
  const overOwn = judged((name, p) => passGate(name, p) + (p === 1 ? 0.01 : 0));
  expect(overOwn.map(({ over }) => over)).toEqual(
    CASE_NAMES.map((name) => [
      { bound_ms: passGate(name, 1), ms: passGate(name, 1) + 0.01, pass: 2, run: "slowest" },
    ])
  );
  expect(passGate(CASE_NAMES[0], 1) + 0.01).toBeLessThan(passGate(CASE_NAMES[0], 0));
});

test("every ratio is capped at 1: where c04d7c22 ran slower on the node than on e2-standard, in the run or in a pass, the head is held to the unscaled e2 gates", () => {
  const baseline = Array.from({ length: PASSES }, () =>
    Object.fromEntries(CASE_NAMES.map((name) => [name, C04D_E2_MEDIANS[name] * 2]))
  );
  const judged = (extra: number) =>
    judge({
      baseline,
      c04dE2: C04D_E2_MEDIANS,
      cap: RATIO_CAP,
      e2Gates: E2_GATES,
      head: baseline.map(() => flat((name) => E2_GATES[name] + extra)),
    });
  const at = judged(0);
  expect(at.map(({ gate_ms, ratio }) => [gate_ms, ratio])).toEqual(
    CASE_NAMES.map((name) => [E2_GATES[name], 1])
  );
  expect(at.flatMap(({ passes }) => passes.map(({ ratio }) => ratio))).toEqual(
    runs(CASE_NAMES.length * PASSES, 1)
  );
  expect(at.flatMap(({ over }) => over)).toEqual([]);
  expect(judged(0.01).map(({ over }) => over.map(({ bound_ms, run }) => [run, bound_ms]))).toEqual(
    CASE_NAMES.map((name) => [["median", E2_GATES[name]]])
  );
});

test("a pass of either page that misses a case or names one the tool lacks is refused, as are c04d7c22's passes that are not the head's and an even count of passes, so no case goes unjudged", () => {
  const atGate = flat((name) => E2_GATES[name]);
  const judgeHead = (head: Pass[], baseline?: Record<string, number>[]) =>
    judge({ baseline, c04dE2: C04D_E2_MEDIANS, cap: RATIO_CAP, e2Gates: E2_GATES, head });
  const missing = new Map(atGate);
  missing.delete(CASE_NAMES[0]);
  const extra = new Map(atGate).set("a case the tool lacks", { sizes: {}, times: [1] });
  expect(() => judgeHead([missing])).toThrow(`the head's pass 1: ${CASE_NAMES[0]} not measured`);
  expect(() => judgeHead([extra])).toThrow(
    `the head's pass 1: no case for ["a case the tool lacks"]`
  );
  expect(() => passMedians(missing)).toThrow(`c04d7c22's pass: ${CASE_NAMES[0]} not measured`);
  expect(() => passMedians(extra)).toThrow(
    `c04d7c22's pass: no case for ["a case the tool lacks"]`
  );
  const medians = passMedians(atGate);
  expect(() => judgeHead([atGate, atGate, atGate], [medians, medians])).toThrow(
    "2 passes of c04d7c22's page for 3 of the head's"
  );
  const { [CASE_NAMES[0]]: _, ...short } = medians;
  expect(() => judgeHead([atGate], [short])).toThrow(
    `c04d7c22's pass 1: no figure for ["${CASE_NAMES[0]}"]`
  );
  expect(() => judgeHead([atGate, atGate])).toThrow("not an odd count");
});

test("the run on e2-standard times the head's page once and holds it to the unscaled gates, never timing c04d7c22's page: every case at its gate passes and a hundredth of a millisecond over fails each median", async () => {
  for (const extra of [0, 0.01]) {
    const head = measurer(() => flat((name) => E2_GATES[name] + extra));
    const baseline = measurer(() => flat(() => 1));
    const { code, stderr, stdout } = await run(STANDARD_NODE, {
      baseline: baseline.measure,
      head: head.measure,
    });
    expect({ baseline: baseline.calls.count, head: head.calls.count }).toEqual({
      baseline: 0,
      head: 1,
    });
    const line = lineOf(stdout);
    expect(line.node).toEqual({ name: STANDARD_NODE, type: BASE_NODE_TYPE });
    expect(line.passes).toEqual(["head"]);
    expect(line.cases.map(({ gate_ms }: { gate_ms: number }) => gate_ms)).toEqual(
      CASE_NAMES.map((name) => E2_GATES[name])
    );
    expect({ code, stderr }).toEqual(
      extra === 0
        ? { code: 0, stderr: [] }
        : {
            code: 1,
            stderr: CASE_NAMES.map(
              (name) =>
                `CARRY-TIMING ${name} is over its gate: median ${E2_GATES[name] + 0.01} ms, bound ${E2_GATES[name]} ms`
            ),
          }
    );
  }
});

test("the run on c2d-highcpu times c04d7c22's page and the head's in turn, five passes each, c04d7c22's first on odd passes, and holds the head to each case's gates scaled by c04d7c22's medians in that run: the figures that pass on e2-standard fail there, and the scaled gates pass", async () => {
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  for (const atC2d of [false, true]) {
    const baseline = measurer(() => flat(c04d));
    const head = measurer(() =>
      flat((name) => (atC2d ? medianGate(name, c04d(name)) : E2_GATES[name]))
    );
    const { code, stderr, stdout } = await run(C2D_NODE, {
      baseline: baseline.measure,
      head: head.measure,
    });
    expect({ baseline: baseline.calls.count, head: head.calls.count }).toEqual({
      baseline: PASSES,
      head: PASSES,
    });
    const line = lineOf(stdout);
    expect(line.node).toEqual({ name: C2D_NODE, type: C2D_NODE_TYPE });
    expect(line.passes).toEqual(
      [1, 2, 3, 4, 5].flatMap((p) => (p % 2 === 1 ? ["c04d7c22", "head"] : ["head", "c04d7c22"]))
    );
    expect(
      line.cases.map(({ c04d_median_ms, gate_ms }: { c04d_median_ms: number; gate_ms: number }) => [
        c04d_median_ms,
        gate_ms,
      ])
    ).toEqual(CASE_NAMES.map((name) => [c04d(name), medianGate(name, c04d(name))]));
    expect({ code, stderr }).toEqual(
      atC2d
        ? { code: 0, stderr: [] }
        : {
            code: 1,
            stderr: CASE_NAMES.flatMap((name) => [
              `CARRY-TIMING ${name} is over its gate: median ${E2_GATES[name]} ms, bound ${medianGate(name, c04d(name))} ms`,
              ...[1, 2, 3, 4, 5].map(
                (p) =>
                  `CARRY-TIMING ${name} is over its gate: slowest ${E2_GATES[name]} ms, bound ${slowestGate(name, c04d(name))} ms (pass ${p})`
              ),
            ]),
          }
    );
  }
});

test("the run on c2d-highcpu with no c04d7c22 page to time, on a node of another type, or with no node name, measures nothing and is refused with exit 2", async () => {
  for (const [name, why, withBaseline] of [
    [
      C2D_NODE,
      "c2d-highcpu, whose gates need c04d7c22's page, and CARRY_TIMING_BASELINE names none",
      false,
    ],
    [HIGHMEM_NODE, "e2-highmem, not e2-standard or c2d-highcpu", true],
    [C2D_HIGHMEM_NODE, "c2d-highmem, not e2-standard or c2d-highcpu", true],
    ["", "unknown, not e2-standard or c2d-highcpu", true],
  ] as const) {
    const head = measurer(() => flat(() => 1));
    const baseline = measurer(() => flat(() => 1));
    const result = await run(name, {
      baseline: withBaseline ? baseline.measure : undefined,
      head: head.measure,
    });
    expect({ calls: head.calls.count + baseline.calls.count, result }).toEqual({
      calls: 0,
      result: {
        code: 2,
        stderr: [`CARRY-TIMING not run: node "${name}" is of type ${why}`],
        stdout: [],
      },
    });
  }
});

test(
  "on a node of another type, with no node name, or on c2d-highcpu where CARRY_TIMING_BASELINE names no page, the tool times nothing: it says it did not run and exits 2",
  async () => {
    for (const [node, why] of [
      [HIGHMEM_NODE, "e2-highmem, not e2-standard or c2d-highcpu"],
      [C2D_HIGHMEM_NODE, "c2d-highmem, not e2-standard or c2d-highcpu"],
      [undefined, "unknown, not e2-standard or c2d-highcpu"],
      [
        C2D_NODE,
        "c2d-highcpu, whose gates need c04d7c22's page, and CARRY_TIMING_BASELINE names none",
      ],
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
        stderr: `CARRY-TIMING not run: node "${node ?? ""}" is of type ${why}\n`,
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
    const [first] = judge({
      baseline: undefined,
      c04dE2: C04D_E2_MEDIANS,
      cap: RATIO_CAP,
      e2Gates: uniform(gate),
      head: [pass(() => times)],
    });
    expect(first.median_ms).toBe(gate / 2);
    expect(first.over).toEqual([]);
    times[0] = gate * 1.4;
    expect(over(gate, times)).toEqual(["median"]);
  }
});

test("a statistic over its bound keeps its time unrounded, and a case of an even or no count of runs is refused", () => {
  const [first] = judge({
    baseline: undefined,
    c04dE2: C04D_E2_MEDIANS,
    cap: RATIO_CAP,
    e2Gates: uniform(50),
    head: [pass(() => [10, 50.004, 60])],
  });
  expect(first.over).toEqual([{ bound_ms: 50, ms: 50.004, run: "median" }]);
  expect(() => over(50, [])).toThrow("not an odd count");
  expect(() => over(50, [10, 20])).toThrow("not an odd count");
});
