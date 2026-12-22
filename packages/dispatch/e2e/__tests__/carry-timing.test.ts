import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { CARRY_TIMING_PAGE, type CarryTimingPage } from "@legion/proof-editor/testing";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  ALIGNMENT_GATE_MS,
  ALIGNMENT_RUNS,
  type Baseline,
  C04D_COMMIT,
  C04D_E2_MEDIANS,
  CASE_NAMES,
  CASES,
  type CaseTiming,
  COLLECTED_NAME,
  CONTROL_RUNS,
  type CollectedPass,
  caseRecord,
  E2_GATES,
  judge,
  judgeCollected,
  PASSES,
  type Pass,
  PLAN_GATE_MS,
  PLAN_RUNS,
  type Pod,
  passMedians,
  run,
  SLOWEST_PER_GATE,
} from "../tools/carry-timing";
import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  C2D_HIGHMEM_NODE,
  C2D_NODE,
  C2D_STANDARD_NODE,
  CUT_C2D_NODE,
  checkouts,
  collectedAt,
  E2_MEDIUM_NODE,
  expectTimed,
  flat,
  HIGHMEM_NODE,
  lineOf,
  measurer,
  notRun,
  pass,
  pod,
  runOn,
  runs,
  STANDARD_NODE,
  UNKNOWN_NODE,
} from "./carry-timing-fixtures";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** A page that is nowhere, which a run must refuse as c04d7c22's rather than fail to bundle. */
const MISSING_PAGE = fileURLToPath(new URL("./no-such-carry-timing-page.ts", import.meta.url));

const checkout = checkouts(temporaryDirectories("carry-timing"));

/** Every case's gate set to `gate`. */
function uniform(gate: number): Record<string, number> {
  return Object.fromEntries(CASE_NAMES.map((name) => [name, gate]));
}

/** Which of the first case's median and slowest run is over its bound on e2-standard, where every
 *  case's gate is `gate` and its runs are `times`. */
function over(gate: number, times: readonly number[]): readonly string[] {
  const [first] = judge({
    baseline: undefined,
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

/** The node as the line records a run on `name`, of `type`, which the metadata server verified
 *  or not, in the pod `pod` makes and a browser that sees 8 cores. */
function nodeRecord(name: string, type: string, verified = false) {
  return {
    arch: "x64",
    cores: 8,
    cpu_limit_millicores: 8000,
    cpu_request_millicores: 4000,
    name,
    type,
    type_verified: verified,
  };
}

/** The pages a paired run times, in order: c04d7c22's first on odd passes. */
const PAIRED_ORDER = [1, 2, 3, 4, 5].flatMap((p) =>
  p % 2 === 1 ? ["c04d7c22", "head"] : ["head", "c04d7c22"]
);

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

/** The run on c2d-highcpu with `baseline` as c04d7c22's page, whose passes `c04d` gives, one each
 *  call, and the head's page at every case's e2 gate: what it answered, and how many passes of
 *  c04d7c22's page and of the head's it timed. */
async function pairedAtGates(baseline: Omit<Baseline, "measure">, c04d: (call: number) => Pass) {
  const c04dPage = measurer(c04d);
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const result = await run(pod(C2D_NODE), {
    baseline: { ...baseline, measure: () => c04dPage.measure },
    head: head.measure,
  });
  return { ...result, calls: [c04dPage.calls.count, head.calls.count] };
}

/** What `pairedAtGates` answers where c04d7c22 misses its e2-standard gates for `reasons`. */
function tooSlowToJudge(...reasons: string[]) {
  return {
    calls: [PASSES, PASSES],
    code: 2 as const,
    stderr: [
      `CARRY-TIMING not run: node type c2d-highcpu (unverified) is too slow to judge: ${reasons.join("; ")}`,
    ],
    stdout: [],
  };
}

test("a paired run in which c04d7c22's median of a case over the passes is over that case's e2-standard gate is no result, for one case as for every case: the node is too slow to judge, so the run prints no line, says it did not run and exits 2, though the head is at its gates, where c04d7c22 at each gate is judged", async () => {
  const baseline = checkout();
  const atGates = await pairedAtGates(baseline, () => flat((name) => E2_GATES[name]));
  expect({ calls: atGates.calls, code: atGates.code, stderr: atGates.stderr }).toEqual({
    calls: [PASSES, PASSES],
    code: 0,
    stderr: [],
  });
  const slow = CASE_NAMES[CASE_NAMES.length - 1];
  expect(
    await pairedAtGates(baseline, () => flat((name) => E2_GATES[name] + (name === slow ? 0.01 : 0)))
  ).toEqual(
    tooSlowToJudge(
      `c04d7c22's median is over its e2-standard gate for ${slow} (${E2_GATES[slow] + 0.01} ms, gate ${E2_GATES[slow]} ms)`
    )
  );
  expect(await pairedAtGates(baseline, () => flat((name) => E2_GATES[name] * 2))).toEqual(
    tooSlowToJudge(
      `c04d7c22's median is over its e2-standard gate for ${CASE_NAMES.map(
        (name) => `${name} (${E2_GATES[name] * 2} ms, gate ${E2_GATES[name]} ms)`
      ).join(", ")}`,
      `c04d7c22's slowest run is over its pass's slowest gate for ${CASE_NAMES.flatMap((name) =>
        Array.from(
          { length: PASSES },
          (_, at) =>
            `${name} (pass ${at + 1}: ${E2_GATES[name] * 2} ms, gate ${E2_GATES[name] * 1.5} ms)`
        )
      ).join(", ")}`
    )
  );
});

test("a paired run in which c04d7c22's slowest run of a case in a pass is over that pass's slowest gate is no result, though each of its medians is within its gate: the node is too slow to judge, so the run prints no line, says it did not run, naming the case and the pass, and exits 2, where c04d7c22's slowest run at that gate is judged; on a node faster than e2-standard the pass's gate is 1.5 times the e2-standard gate scaled down by the pass's ratio, so a slowest run under the unscaled bound and over the scaled one is refused too", async () => {
  const baseline = checkout();
  // c04d7c22 runs at `speed` times its e2-standard medians, and one run of `slow`, in the third
  // pass, takes `ms`; the median of every pass stays put.
  const oneSlowRun = (speed: number, slow: string, ms: number) =>
    pairedAtGates(baseline, (call) =>
      pass((name, gate) => {
        const times = runs(
          gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS,
          C04D_E2_MEDIANS[name] * speed
        );
        return name === slow && call === 2 ? [ms, ...times.slice(1)] : times;
      })
    );
  const notRun = (stderr: readonly string[]) =>
    stderr.filter((line) => line.startsWith("CARRY-TIMING not run"));
  for (const speed of [1, 0.5]) {
    for (const slow of [CASE_NAMES[0], CASE_NAMES[CASE_NAMES.length - 1]]) {
      const gate = E2_GATES[slow] * 1.5 * speed;
      const atGate = await oneSlowRun(speed, slow, gate);
      expect({ calls: atGate.calls, notRun: notRun(atGate.stderr) }).toEqual({
        calls: [PASSES, PASSES],
        notRun: [],
      });
      if (speed === 1) expect(atGate.code).toBe(0);
      expect(await oneSlowRun(speed, slow, gate + 0.01)).toEqual(
        tooSlowToJudge(
          `c04d7c22's slowest run is over its pass's slowest gate for ${slow} (pass 3: ${gate + 0.01} ms, gate ${gate} ms)`
        )
      );
    }
  }
});

test("a pass of either page that misses a case or names one the tool lacks is refused, as are c04d7c22's passes that are not the head's and an even count of passes, so no case goes unjudged", () => {
  const atGate = flat((name) => E2_GATES[name]);
  const judgeHead = (head: Pass[], baseline?: Record<string, number>[]) =>
    judge({ baseline, e2Gates: E2_GATES, head });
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

/** The case whose c04d7c22 medians scale the collected-answer case's gate in a paired run, written
 *  out so that the rows hold the tool to it. */
const COLLECTED_RATIO_CASE = "evidence 998 by 999";

test("the collected-answer case, which only the head's page times, borrows the ratio of evidence 998 by 999, the one whole planCarry both pages time that aligns: on e2-standard its median is held to an alignment's 50 ms and its slowest run to 75 ms, in a paired run to those gates times c04d7c22's medians of evidence 998 by 999 alone, its control must be over the case's gate, and a head pass without the case is refused", () => {
  const at = (ms: number, slowest: number, controlMs = 1_000): CollectedPass => ({
    case: { sizes: {}, times: [...runs(ALIGNMENT_RUNS - 1, ms), slowest] },
    control: { sizes: {}, times: runs(CONTROL_RUNS, controlMs) },
  });
  const e2 = (collected: CollectedPass) =>
    judgeCollected({ baseline: undefined, head: [collected] });
  const atGate = e2(at(50, 75));
  expect({
    c04d: atGate.c04d_median_ms,
    gate: atGate.gate_ms,
    name: atGate.name,
    over: atGate.over,
    ratio: atGate.ratio,
    ratioOf: atGate.ratio_of,
  }).toEqual({
    c04d: null,
    gate: ALIGNMENT_GATE_MS,
    name: "collected answer of 60000 structs",
    over: [],
    ratio: 1,
    ratioOf: COLLECTED_RATIO_CASE,
  });
  expect(e2(at(50.01, 75)).over).toEqual([{ bound_ms: 50, ms: 50.01, run: "median" }]);
  expect(e2(at(50, 75.01)).over).toEqual([{ bound_ms: 75, ms: 75.01, run: "slowest" }]);
  expect(e2(at(10, 10, 50)).control.over_gate).toBe(false);
  expect(e2(at(10, 10, 50.01)).control).toEqual({
    median_ms: 50.01,
    name: "collected answer of 60000 structs, decoded at each token",
    over_gate: true,
    sizes: {},
    times_ms: [runs(CONTROL_RUNS, 50.01)],
  });
  // Every other case at its e2 median, so only evidence 998 by 999's half can halve the gate.
  const loads = [1.1, 0.9, 1, 1.2, 0.8];
  const c04d = (name: string, load: number) =>
    C04D_E2_MEDIANS[name] * (name === COLLECTED_RATIO_CASE ? 0.5 : 1) * load;
  const baseline = loads.map((load) =>
    Object.fromEntries(CASE_NAMES.map((name) => [name, c04d(name, load)]))
  );
  const slowestGates = loads.map(
    (load) =>
      ALIGNMENT_GATE_MS *
      SLOWEST_PER_GATE *
      Math.min(1, c04d(COLLECTED_RATIO_CASE, load) / C04D_E2_MEDIANS[COLLECTED_RATIO_CASE])
  );
  const paired = (extra: number) =>
    judgeCollected({
      baseline,
      head: slowestGates.map((slowest) => at(25 + extra, slowest + extra)),
    });
  const scaled = paired(0);
  expect({
    c04d: scaled.c04d_median_ms,
    gate: scaled.gate_ms,
    over: scaled.over,
    slowestGates: scaled.passes.map(({ slowest_gate_ms }) => slowest_gate_ms),
  }).toEqual({ c04d: c04d(COLLECTED_RATIO_CASE, 1), gate: 25, over: [], slowestGates });
  expect(paired(0.01).over.map(({ pass, run }) => ({ pass, run }))).toEqual([
    { pass: undefined, run: "median" },
    ...loads.map((_, p) => ({ pass: p + 1, run: "slowest" as const })),
  ]);
  expect(() =>
    judgeCollected({ baseline: undefined, head: [at(10, 10), undefined, at(10, 10)] })
  ).toThrow(`the head's pass 2: ${COLLECTED_NAME} not measured`);
});

test("the run judges the collected-answer case and its control on the head's page alone, where c04d7c22's page has no such case: its line records them, the case over its gate or its control not over it fails the run with exit 1 and a line on stderr, and a head pass that did not time the case is refused", async () => {
  const confirmed = pod(STANDARD_NODE, { machineType: async () => "e2-standard-32" });
  const unpaired = async (collected: CollectedPass | undefined) => {
    const head = measurer(
      () => flat((name) => E2_GATES[name]),
      8,
      () => collected
    );
    return run(confirmed, { baseline: undefined, head: head.measure });
  };
  const within = await unpaired(collectedAt(50, 50.01));
  expect({ code: within.code, stderr: within.stderr }).toEqual({ code: 0, stderr: [] });
  expect(lineOf(within.stdout).collected).toMatchObject({
    control: { median_ms: 50.01, over_gate: true },
    gate_ms: 50,
    median_ms: 50,
    name: COLLECTED_NAME,
  });
  expect(await unpaired(collectedAt(50.01, 500))).toMatchObject({
    code: 1,
    stderr: [
      `CARRY-TIMING ${COLLECTED_NAME} is over its gate on node type e2-standard-32: median 50.01 ms, bound 50 ms`,
    ],
  });
  expect(await unpaired(collectedAt(10, 50))).toMatchObject({
    code: 1,
    stderr: [
      `CARRY-TIMING ${COLLECTED_NAME}, decoded at each token is not over its case's gate on node type e2-standard-32: median 50 ms, gate 50 ms`,
    ],
  });
  await expect(unpaired(undefined)).rejects.toThrow(
    `the head's pass 1: ${COLLECTED_NAME} not measured`
  );
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  const gate =
    ALIGNMENT_GATE_MS *
    Math.min(1, c04d(COLLECTED_RATIO_CASE) / C04D_E2_MEDIANS[COLLECTED_RATIO_CASE]);
  const { commit, env, page } = checkout();
  for (const extra of [0, 0.01]) {
    const baseline = measurer(
      () => flat(c04d),
      8,
      () => undefined
    );
    const head = measurer(
      () => flat((name) => medianGate(name, c04d(name))),
      8,
      () => collectedAt(gate + extra, 500)
    );
    const { code, stderr, stdout } = await run(pod(C2D_NODE), {
      baseline: { commit, env, measure: () => baseline.measure, page },
      head: head.measure,
    });
    expect({ code, stderr }).toEqual(
      extra === 0
        ? { code: 0, stderr: [] }
        : {
            code: 1,
            stderr: [
              `CARRY-TIMING ${COLLECTED_NAME} is over its gate on node type c2d-highcpu (unverified): median ${gate + extra} ms, bound ${gate} ms`,
            ],
          }
    );
    expect(lineOf(stdout).collected).toMatchObject({
      c04d_median_ms: c04d(COLLECTED_RATIO_CASE),
      gate_ms: gate,
      ratio_of: COLLECTED_RATIO_CASE,
    });
  }
});

test("the run on an e2-standard the metadata server confirms times the head's page once and holds it to the unscaled gates, never timing c04d7c22's page: every case at its gate passes and a hundredth of a millisecond over fails each median", async () => {
  for (const extra of [0, 0.01]) {
    const head = measurer(() => flat((name) => E2_GATES[name] + extra));
    const baseline = measurer(() => flat(() => 1));
    const { code, stderr, stdout } = await run(
      pod(STANDARD_NODE, { machineType: async () => "e2-standard-32" }),
      {
        baseline: {
          commit: C04D_COMMIT,
          env: {},
          measure: () => baseline.measure,
          page: CARRY_TIMING_PAGE,
        },
        head: head.measure,
      }
    );
    expect({ baseline: baseline.calls.count, head: head.calls.count }).toEqual({
      baseline: 0,
      head: 1,
    });
    const line = lineOf(stdout);
    expect(line.node).toEqual(nodeRecord(STANDARD_NODE, "e2-standard-32", true));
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
                `CARRY-TIMING ${name} is over its gate on node type e2-standard-32: median ${E2_GATES[name] + 0.01} ms, bound ${E2_GATES[name]} ms`
            ),
          }
    );
  }
});

test("an e2-standard name the metadata server does not confirm runs paired, never on the fixed gates: five passes of each page, the line's type e2-standard and unverified, and with no c04d7c22 page it is refused with exit 2", async () => {
  const { commit, env, page } = checkout();
  const baseline = measurer(() => flat((name) => C04D_E2_MEDIANS[name]));
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const timed = await run(pod(STANDARD_NODE), {
    baseline: { commit, env, measure: () => baseline.measure, page },
    head: head.measure,
  });
  const { node, passes } = lineOf(timed.stdout);
  expect({
    calls: [baseline.calls.count, head.calls.count],
    code: timed.code,
    node,
    passes,
  }).toEqual({
    calls: [PASSES, PASSES],
    code: 0,
    node: nodeRecord(STANDARD_NODE, "e2-standard"),
    passes: PAIRED_ORDER,
  });
  expect(await run(pod(STANDARD_NODE), { baseline: undefined, head: head.measure })).toEqual({
    code: 2,
    stderr: [
      `CARRY-TIMING not run: the gates on node "${STANDARD_NODE}" of type e2-standard, which the metadata server does not confirm, need c04d7c22's page, and none was given`,
    ],
    stdout: [],
  });
});

test("the run on c2d-highcpu times c04d7c22's page and the head's in turn, five passes each, c04d7c22's first on odd passes, and holds the head to each case's gates scaled by c04d7c22's medians in that run: the figures that pass on e2-standard fail there, and the scaled gates pass", async () => {
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  const { commit, env, page } = checkout();
  for (const atC2d of [false, true]) {
    const baseline = measurer(() => flat(c04d));
    const head = measurer(() =>
      flat((name) => (atC2d ? medianGate(name, c04d(name)) : E2_GATES[name]))
    );
    const { code, stderr, stdout } = await run(pod(C2D_NODE), {
      baseline: { commit, env, measure: () => baseline.measure, page },
      head: head.measure,
    });
    expect({ baseline: baseline.calls.count, head: head.calls.count }).toEqual({
      baseline: PASSES,
      head: PASSES,
    });
    const line = lineOf(stdout);
    expect(line.node).toEqual(nodeRecord(C2D_NODE, "c2d-highcpu"));
    expect(line.passes).toEqual(PAIRED_ORDER);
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
              `CARRY-TIMING ${name} is over its gate on node type c2d-highcpu (unverified): median ${E2_GATES[name]} ms, bound ${medianGate(name, c04d(name))} ms`,
              ...[1, 2, 3, 4, 5].map(
                (p) =>
                  `CARRY-TIMING ${name} is over its gate on node type c2d-highcpu (unverified): slowest ${E2_GATES[name]} ms, bound ${slowestGate(name, c04d(name))} ms (pass ${p})`
              ),
            ]),
          }
    );
  }
});

test("a c2d-standard node runs paired: the run times c04d7c22's page and the head's in turn, five passes each, and the line records the node's type with the cores, the CPU request and limit and the architecture it accepted", async () => {
  const { commit, env, page } = checkout();
  const baseline = measurer(() => flat((name) => C04D_E2_MEDIANS[name]));
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const { code, stderr, stdout } = await run(pod(C2D_STANDARD_NODE), {
    baseline: { commit, env, measure: () => baseline.measure, page },
    head: head.measure,
  });
  const { node, passes } = lineOf(stdout);
  expect({ calls: [baseline.calls.count, head.calls.count], code, node, passes, stderr }).toEqual({
    calls: [PASSES, PASSES],
    code: 0,
    node: nodeRecord(C2D_STANDARD_NODE, "c2d-standard"),
    passes: PAIRED_ORDER,
    stderr: [],
  });
});

test("a node whose name holds no machine type runs paired as type unknown, which the line records and each gate it names on stderr carries", async () => {
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  const { commit, env, page } = checkout();
  const baseline = measurer(() => flat(c04d));
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const { code, stderr, stdout } = await run(pod(UNKNOWN_NODE), {
    baseline: { commit, env, measure: () => baseline.measure, page },
    head: head.measure,
  });
  const { node, passes } = lineOf(stdout);
  expect({ calls: [baseline.calls.count, head.calls.count], code, node, passes }).toEqual({
    calls: [PASSES, PASSES],
    code: 1,
    node: nodeRecord(UNKNOWN_NODE, "unknown"),
    passes: PAIRED_ORDER,
  });
  const [first] = CASE_NAMES;
  expect(stderr[0]).toBe(
    `CARRY-TIMING ${first} is over its gate on node type unknown (unverified): median ${E2_GATES[first]} ms, bound ${medianGate(first, c04d(first))} ms`
  );
  expect(stderr).toHaveLength(CASE_NAMES.length * (1 + PASSES));
  expect(
    stderr.filter((line) => !line.includes(" is over its gate on node type unknown (unverified): "))
  ).toEqual([]);
});

test("a node of a shared-core machine type, e2-micro, e2-small, e2-medium, f1-micro or g1-small, times nothing and is refused with exit 2, where the same run on c2d-highcpu times", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const [node, type] of [
    ["gk3-example-cluster-nap-e2-micro-nodehash-m4xz", "e2-micro"],
    ["gk3-example-cluster-nap-e2-small-nodehash-s9vn", "e2-small"],
    [E2_MEDIUM_NODE, "e2-medium"],
    ["gk3-example-cluster-nap-f1-micro-nodehash-t6cw", "f1-micro"],
    ["gk3-example-cluster-nap-g1-small-nodehash-h2jd", "g1-small"],
  ] as const) {
    expect(await runOn(checked, pod(node))).toEqual(
      notRun(`node "${node}" is of type ${type}, a shared-core type`)
    );
  }
});

test("a pod whose CPU request and limit are not the e2 gates' Job's 4,000 and 8,000 millicores, or that the Job does not hand in, times nothing and is refused with exit 2, on e2-standard as on c2d-highcpu", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const [node, cpuRequest, cpuLimit, figures] of [
    [C2D_NODE, "2000", "8000", "is 2000m and its limit 8000m"],
    [C2D_NODE, "4000", "16000", "is 4000m and its limit 16000m"],
    [C2D_NODE, "4", "8", "is 4m and its limit 8m"],
    [C2D_NODE, undefined, "8000", "is unset and its limit 8000m"],
    [C2D_NODE, "4000", undefined, "is 4000m and its limit unset"],
    [STANDARD_NODE, "8000", "8000", "is 8000m and its limit 8000m"],
  ] as const) {
    expect(await runOn(checked, pod(node, { cpuLimit, cpuRequest }))).toEqual(
      notRun(`the pod's CPU request ${figures}, not 4000m and 8000m`)
    );
  }
});

test("a run on an architecture other than x64 times nothing and is refused with exit 2, on e2-standard as on c2d-highcpu", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const node of [C2D_NODE, STANDARD_NODE]) {
    expect(await runOn(checked, pod(node, { arch: "arm64" }))).toEqual(
      notRun("this process runs on arm64, not x64")
    );
  }
});

test("a run whose Chromium sees other than the e2 gates' 8 cores stops at its first pass, judges nothing and is refused with exit 2, on e2-standard as on c2d-highcpu", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const [on, cores, page] of [
    [pod(C2D_NODE), 16, "c04d7c22"],
    [pod(C2D_NODE), 4, "c04d7c22"],
    [pod(STANDARD_NODE, { machineType: async () => "e2-standard-32" }), 16, "head"],
    [pod(CUT_C2D_NODE), 112, "c04d7c22"],
  ] as const) {
    expect(await runOn(checked, on, cores)).toEqual(
      notRun(`Chromium saw ${cores} cores timing the ${page} page, not 8`, 1)
    );
  }
});

test("a run whose cgroup enforces a CPU limit other than the one the Job states, none, or one that cannot be read, times nothing and is refused with exit 2, on e2-standard as on c2d-highcpu", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const [node, enforced, reason] of [
    [
      C2D_NODE,
      16_000,
      "the pod's cgroup enforces a CPU limit of 16000m, where the Job states 8000m",
    ],
    [
      STANDARD_NODE,
      4_000,
      "the pod's cgroup enforces a CPU limit of 4000m, where the Job states 8000m",
    ],
    [C2D_NODE, null, "the pod's cgroup enforces no CPU limit, where the Job states 8000m"],
    [
      C2D_NODE,
      undefined,
      "the pod's cgroup CPU limit cannot be read, from cpu.max or the cfs quota",
    ],
  ] as const) {
    expect(await runOn(checked, pod(node, { cgroupCpuLimit: () => enforced }))).toEqual(
      notRun(reason)
    );
  }
});

test("where the metadata server names a machine type the node's name does not begin, or a shared-core one, the run times nothing and is refused with exit 2: an e2-standard name on a c2d-highcpu machine gets no unscaled gates", async () => {
  const checked = checkout();
  await expectTimed(checked);
  for (const [node, machineType, reason] of [
    [
      STANDARD_NODE,
      "c2d-highcpu-16",
      `node "${STANDARD_NODE}" reads as type e2-standard, but the metadata server names machine type c2d-highcpu-16`,
    ],
    [
      C2D_NODE,
      "e2-standard-32",
      `node "${C2D_NODE}" reads as type c2d-highcpu, but the metadata server names machine type e2-standard-32`,
    ],
    [
      UNKNOWN_NODE,
      "g1-small",
      "the metadata server names machine type g1-small, a shared-core type",
    ],
  ] as const) {
    expect(await runOn(checked, pod(node, { machineType: async () => machineType }))).toEqual(
      notRun(reason)
    );
  }
});

test("where the metadata server names the machine type, the line records it as verified: an e2-standard-32 under an e2-standard name runs unpaired, and a name that holds no type runs paired under the type the server names", async () => {
  const checked = checkout();
  for (const [node, machineType, calls] of [
    [STANDARD_NODE, "e2-standard-32", 1],
    [UNKNOWN_NODE, "c2d-standard-8", 2 * PASSES],
  ] as const) {
    const timed = await runOn(checked, pod(node, { machineType: async () => machineType }));
    expect({ calls: timed.calls, code: timed.code, node: lineOf(timed.stdout).node }).toEqual({
      calls,
      code: 0,
      node: nodeRecord(node, machineType, true),
    });
  }
});

test("a node whose name GKE cut, c2d-highcp of a c2d-highcpu-112, runs paired: the line records the metadata server's c2d-highcpu-112 as verified where the server answers, and the name's c2d-highcp as unverified where it does not, which each gate it names on stderr says", async () => {
  const checked = checkout();
  const verified = await runOn(
    checked,
    pod(CUT_C2D_NODE, { machineType: async () => "c2d-highcpu-112" })
  );
  expect({
    calls: verified.calls,
    code: verified.code,
    node: lineOf(verified.stdout).node,
  }).toEqual({
    calls: 2 * PASSES,
    code: 0,
    node: nodeRecord(CUT_C2D_NODE, "c2d-highcpu-112", true),
  });
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * factor(name);
  const baseline = measurer(() => flat(c04d));
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const { commit, env, page } = checked;
  const unverified = await run(pod(CUT_C2D_NODE), {
    baseline: { commit, env, measure: () => baseline.measure, page },
    head: head.measure,
  });
  expect({
    calls: [baseline.calls.count, head.calls.count],
    code: unverified.code,
    node: lineOf(unverified.stdout).node,
  }).toEqual({ calls: [PASSES, PASSES], code: 1, node: nodeRecord(CUT_C2D_NODE, "c2d-highcp") });
  expect(
    unverified.stderr.filter(
      (line) => !line.includes(" is over its gate on node type c2d-highcp (unverified): ")
    )
  ).toEqual([]);
});

/** The runs the tool refuses before it times or bundles anything, none of which reaches git: each
 *  a pod, the page `CARRY_TIMING_BASELINE` names or none, and the reason. Those marked
 *  `pastHost` are refused after the pod's own readings, the architecture, the cgroup and the
 *  metadata server, which differ from host to host, so only a run with stubbed readings reaches
 *  their reason. */
const REFUSED: readonly {
  readonly on: Pod;
  readonly page?: string;
  readonly reason: string;
  readonly pastHost?: true;
}[] = [
  {
    on: pod(E2_MEDIUM_NODE),
    page: CARRY_TIMING_PAGE,
    reason: `node "${E2_MEDIUM_NODE}" is of type e2-medium, a shared-core type`,
  },
  {
    on: pod(STANDARD_NODE, { cpuLimit: undefined, cpuRequest: undefined }),
    reason: "the pod's CPU request is unset and its limit unset, not 4000m and 8000m",
  },
  {
    on: pod(C2D_NODE),
    pastHost: true,
    reason: `the gates on node "${C2D_NODE}" of type c2d-highcpu need c04d7c22's page, and none was given`,
  },
  {
    on: pod(HIGHMEM_NODE),
    pastHost: true,
    reason: `the gates on node "${HIGHMEM_NODE}" of type e2-highmem need c04d7c22's page, and none was given`,
  },
  {
    on: pod(""),
    pastHost: true,
    reason: `the gates on node "" of type unknown need c04d7c22's page, and none was given`,
  },
  {
    on: pod(C2D_HIGHMEM_NODE),
    page: MISSING_PAGE,
    pastHost: true,
    reason: `"${MISSING_PAGE}" is not the page of ${C04D_COMMIT}: no file resolves from it (ENOENT)`,
  },
];

/** The refused runs that no reading of the host decides, which the tool itself shows. */
const REFUSED_BEFORE_HOST = REFUSED.filter(({ pastHost }) => pastHost === undefined);

test("the run on a shared-core machine type, with no CPU request and limit, on any node but e2-standard with no c04d7c22 page, or with one that names no file, measures nothing and is refused with exit 2", async () => {
  for (const { on, page, reason } of REFUSED) {
    const head = measurer(() => flat(() => 1));
    const baseline = measurer(() => flat(() => 1));
    const result = await run(on, {
      baseline:
        page === undefined
          ? undefined
          : { commit: C04D_COMMIT, env: {}, measure: () => baseline.measure, page },
      head: head.measure,
    });
    expect({ calls: head.calls.count + baseline.calls.count, result }).toEqual({
      calls: 0,
      result: { code: 2, stderr: [`CARRY-TIMING not run: ${reason}`], stdout: [] },
    });
  }
});

test(
  "on a shared-core machine type, or where the Job hands in no CPU request and limit, the tool is refused before any check of the host and times nothing: it says it did not run and exits 2",
  async () => {
    for (const { on, page, reason } of REFUSED_BEFORE_HOST) {
      const { code, stderr, stdout } = await runBounded({
        argv: ["bun", "e2e/tools/carry-timing.ts"],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          HOME: process.env.HOME ?? "",
          PATH: process.env.PATH ?? "",
          ...(on.node === "" ? {} : { CARRY_TIMING_NODE: on.node }),
          ...(on.cpuRequest === undefined ? {} : { CARRY_TIMING_CPU_REQUEST: on.cpuRequest }),
          ...(on.cpuLimit === undefined ? {} : { CARRY_TIMING_CPU_LIMIT: on.cpuLimit }),
          ...(page === undefined ? {} : { CARRY_TIMING_BASELINE: page }),
        },
        from: import.meta.url,
      });
      expect({ code, stderr, stdout }).toEqual({
        code: 2,
        stderr: `CARRY-TIMING not run: ${reason}\n`,
        stdout: "",
      });
    }
  },
  rowLimit(...REFUSED_BEFORE_HOST.map(() => "short" as const))
);

test("c04d7c22's figures on c2d-highcpu are medians: with its runs in each pass and its passes in the run skewed so that their median, mean and slowest differ, each case's gate is the e2 gate times the median of c04d7c22's per-pass medians over its e2 median, and each pass's slowest gate is from that pass's median; the line records its runs as each pass measured them", async () => {
  // Over half of each pass's runs at its median and the rest a quarter above it, within the pass's
  // slowest gate, and loads across the passes whose median is 1, mean 1.3 and slowest 2, the
  // middle pass the slowest.
  const loads = [1, 1.5, 2, 1, 1];
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * 0.2;
  const skewed = (name: string, gate: "alignment" | "plan", load: number) => {
    const count = gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS;
    return [
      ...runs((count - 1) / 2, c04d(name) * load * 1.25),
      ...runs((count + 1) / 2, c04d(name) * load),
    ];
  };
  const baseline = measurer((call) => pass((name, gate) => skewed(name, gate, loads[call])));
  const head = measurer(() => flat((name) => medianGate(name, c04d(name))));
  const { commit, env, page } = checkout();
  const { code, stderr, stdout } = await run(pod(C2D_NODE), {
    baseline: { commit, env, measure: () => baseline.measure, page },
    head: head.measure,
  });
  expect({ code, stderr }).toEqual({ code: 0, stderr: [] });
  const cases: CaseTiming[] = lineOf(stdout).cases;
  expect(
    cases.map(({ c04d_median_ms, gate_ms, passes }) => ({
      c04d_median_ms,
      gate_ms,
      slowest_gates: passes.map(({ slowest_gate_ms }) => slowest_gate_ms),
    }))
  ).toEqual(
    CASE_NAMES.map((name) => ({
      c04d_median_ms: c04d(name),
      gate_ms: medianGate(name, c04d(name)),
      slowest_gates: loads.map((load) => slowestGate(name, c04d(name) * load)),
    }))
  );
  expect(lineOf(stdout).c04d7c22_times_ms).toEqual(
    Object.fromEntries(
      CASES.map(({ gate, name }) => [
        name,
        loads.map((load) => skewed(name, gate, load).map((time) => Math.round(time * 100) / 100)),
      ])
    )
  );
  // The gates c04d7c22's mean and its slowest run would give differ from the median's.
  for (const { gate, name } of CASES) {
    const all = loads.flatMap((load) => skewed(name, gate, load));
    const mean = all.reduce((sum, time) => sum + time) / all.length;
    const figures = [c04d(name), mean, Math.max(...all)];
    expect(new Set(figures.map((figure) => medianGate(name, figure))).size).toBe(3);
  }
});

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

test("the collected-answer case times 15 runs after one it does not time and its control 3, each the whole planCarry of a reconnect's answer in one frame, which asks the frame's delete set and carries the page's KEPT alone, past the collected copy of the page's last letter", async () => {
  const cases = await carryTiming();
  const structs = 2_000;
  const letters = 10;
  const timed = cases.collected(structs, letters, ALIGNMENT_RUNS, false);
  expect(timed.times).toHaveLength(15);
  expect(timed.sizes.unit).toBe(letters + "KEPT".length);
  expect(timed.sizes.answer_structs).toBeGreaterThan(structs);
  expect(timed.sizes.asks).toBeGreaterThan(0);
  expect(cases.collected(structs, letters, CONTROL_RUNS, true).times).toHaveLength(3);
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
    e2Gates: uniform(50),
    head: [pass(() => [10, 50.004, 60])],
  });
  expect(first.over).toEqual([{ bound_ms: 50, ms: 50.004, run: "median" }]);
  expect(() => over(50, [])).toThrow("not an odd count");
  expect(() => over(50, [10, 20])).toThrow("not an odd count");
});
