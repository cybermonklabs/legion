import { expect, test } from "bun:test";
import { readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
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
  caseRecord,
  E2_GATES,
  type Host,
  judge,
  type Measurement,
  PASSES,
  type Pass,
  PLAN_GATE_MS,
  PLAN_RUNS,
  type Pod,
  passMedians,
  podAndMeasurers,
  run,
  SLOWEST_PER_GATE,
} from "../tools/carry-timing";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, gitIn } from "./committed-tree";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** Names of an e2-standard-32, an e2-highmem-16, a c2d-highcpu, a c2d-highmem, a c2d-standard and
 *  an e2-medium node, in the form GKE gives a node of a pool it made itself, and one of a pool
 *  whose name holds a hash and no machine type, with placeholders for the cluster name and the
 *  hash. */
const STANDARD_NODE = "gk3-example-cluster-nap-e2-standard--nodehash-bdhv";
const HIGHMEM_NODE = "gk3-example-cluster-nap-e2-highmem-1-nodehash-vhnr";
const C2D_NODE = "gk3-example-cluster-nap-c2d-highcpu--nodehash-wbzj";
const C2D_HIGHMEM_NODE = "gk3-example-cluster-nap-c2d-highmem--nodehash-z84v";
const C2D_STANDARD_NODE = "gk3-example-cluster-nap-c2d-standard--nodehash-k3mq";
const E2_MEDIUM_NODE = "gk3-example-cluster-nap-e2-medium-nodehash-p7rt";
const UNKNOWN_NODE = "gk3-example-cluster-nap-nodehash-q2wd";
/** A c2d-highcpu-112 node, whose name GKE cut to `c2d-highcp`. */
const CUT_C2D_NODE = "gk3-example-cluster-nap-c2d-highcp-1-nodehash-mcfl";

/** A pod on `node` with the CPU request and limit, in millicores, and the architecture of the Job
 *  the e2 gates were measured in, written out so that the rows hold the tool to them, a cgroup
 *  that enforces that limit and a metadata server that does not answer, and `changes` over
 *  them. */
function pod(node: string, changes: Partial<Omit<Pod, "node">> = {}): Pod {
  return {
    arch: "x64",
    cgroupCpuLimit: () => 8000,
    cpuLimit: "8000",
    cpuRequest: "4000",
    machineType: async () => undefined,
    node,
    ...changes,
  };
}

/** A page that is nowhere, which a run must refuse as c04d7c22's rather than fail to bundle. */
const MISSING_PAGE = fileURLToPath(new URL("./no-such-carry-timing-page.ts", import.meta.url));

/** Where c04d7c22's checkout holds the page, written out so that the rows hold the tool to it. */
const PAGE_IN_CHECKOUT = "packages/proof-editor/tests/carry-timing-page.ts";

const scratch = temporaryDirectories("carry-timing");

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

/** A measurer of `passes`, one each call, counting its calls, in a browser that sees `cores`
 *  cores, the e2 gates' 8 unless a row names others. */
function measurer(passes: (call: number) => Pass, cores = 8) {
  const calls = { count: 0 };
  const measure = async (): Promise<Measurement> => ({
    browser: "chromium 0",
    machine: { hardwareConcurrency: cores, userAgent: "test" },
    pass: passes(calls.count++),
  });
  return { calls, measure };
}

/** The line a run printed. */
function lineOf(stdout: readonly string[]) {
  expect(stdout).toHaveLength(1);
  return JSON.parse(stdout[0].replace(/^CARRY-TIMING /, ""));
}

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

/** A checkout of its own laid out as c04d7c22's is for the tool: the page at its place, a source
 *  of packages/proof-editor, and a copy of the page outside that package, committed at a commit
 *  no row can choose, which a row expects as the page's. git runs there in `env` (`gitIn`), which
 *  a row hands the tool too. */
function checkout() {
  const repo = committed(scratch, {
    [PAGE_IN_CHECKOUT]: "export const page = 1;\n",
    "packages/proof-editor/src/carry.ts": "export const carry = 1;\n",
    "tests/carry-timing-page.ts": "export const page = 1;\n",
  });
  const { env, git } = gitIn(repo);
  return { commit: git("rev-parse", "HEAD"), env, git, page: join(repo, PAGE_IN_CHECKOUT), repo };
}

/** The run in `on`, c2d-highcpu unless a row names another pod, handed `baseline` as c04d7c22's
 *  page, both pages measured at figures that pass in a browser that sees `cores` cores: what it
 *  answered, and how many passes of either page it timed. */
async function runOn(baseline: Omit<Baseline, "measure">, on = pod(C2D_NODE), cores = 8) {
  const head = measurer(() => flat((name) => E2_GATES[name]), cores);
  const c04d = measurer(() => flat((name) => C04D_E2_MEDIANS[name]), cores);
  const { commit, env, page } = baseline;
  const result = await run(on, {
    baseline: { commit, env, measure: () => c04d.measure, page },
    head: head.measure,
  });
  return { ...result, calls: head.calls.count + c04d.calls.count };
}

/** Requires `runOn` to time `baseline`'s page: both pages in every pass, exit 0, and the line
 *  naming the page by its real path and the commit expected. */
async function expectTimed(baseline: Omit<Baseline, "measure">): Promise<void> {
  const { calls, code, stdout } = await runOn(baseline);
  expect({ baseline: lineOf(stdout).baseline, calls, code }).toEqual({
    baseline: { commit: baseline.commit, path: realpathSync(baseline.page) },
    calls: 2 * PASSES,
    code: 0,
  });
}

/** What `runOn` answers where it refuses for `reason` after timing `calls` passes, exit 2. */
function notRun(reason: string, calls = 0) {
  return { calls, code: 2 as const, stderr: [`CARRY-TIMING not run: ${reason}`], stdout: [] };
}

/** What `runOn` answers where it refuses `baseline`'s page for `why`: nothing timed, exit 2. */
function refused({ commit, page }: Omit<Baseline, "measure">, why: string) {
  return notRun(`"${page}" is not the page of ${commit}: ${why}`);
}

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

test("with the host's readings stubbed, the main block's pod passes every check of the host, and its run takes the file CARRY_TIMING_BASELINE names as c04d7c22's page, checked at C04D_COMMIT in the tool's environment, and takes none where the variable is unset or empty", async () => {
  const checked = checkout();
  const timed = measurer(() => flat(() => 1));
  const pages: string[] = [];
  const measure = (page: string) => {
    pages.push(page);
    return timed.measure;
  };
  const host = (variables: Readonly<Record<string, string>>): Host => ({
    arch: "x64",
    env: { ...checked.env, ...variables },
    machineType: async () => undefined,
    measure,
    readFile: (path) => (path === "/sys/fs/cgroup/cpu.max" ? "800000 100000\n" : undefined),
  });
  const mainRun = async (on: Host) => {
    const made = podAndMeasurers(on);
    const result = await run(made.pod, made.measure);
    return { baseline: made.measure.baseline, ...result, calls: timed.calls.count };
  };
  const job = {
    CARRY_TIMING_CPU_LIMIT: "8000",
    CARRY_TIMING_CPU_REQUEST: "4000",
    CARRY_TIMING_NODE: C2D_NODE,
  };
  const named = host({ ...job, CARRY_TIMING_BASELINE: checked.page });
  const handed = { commit: C04D_COMMIT, env: named.env, page: checked.page };
  expect(await mainRun(named)).toEqual({
    baseline: { ...handed, measure },
    ...refused(handed, `its checkout stands at ${checked.commit}`),
  });
  for (const variables of [job, { ...job, CARRY_TIMING_BASELINE: "" }]) {
    expect(await mainRun(host(variables))).toEqual({
      baseline: undefined,
      ...notRun(
        `the gates on node "${C2D_NODE}" of type c2d-highcpu need c04d7c22's page, and none was given`
      ),
    });
  }
  expect(pages).toEqual([CARRY_TIMING_PAGE, CARRY_TIMING_PAGE, CARRY_TIMING_PAGE]);
});

test("a baseline that names the head's own page, in the head's tree, is refused as c04d7c22's with exit 2 and nothing timed, where the same checkout at the commit expected is timed", async () => {
  const checked = checkout();
  await expectTimed(checked);
  writeFileSync(checked.page, "export const page = 2;\n");
  checked.git("commit", "-qam", "the head");
  const head = checked.git("rev-parse", "HEAD");
  expect(await runOn(checked)).toEqual(refused(checked, `its checkout stands at ${head}`));
});

test("a checkout at another commit is refused, though its page is the same file as at the commit expected", async () => {
  const checked = checkout();
  await expectTimed(checked);
  checked.git("commit", "-q", "--allow-empty", "-m", "another");
  const another = checked.git("rev-parse", "HEAD");
  expect(await runOn(checked)).toEqual(refused(checked, `its checkout stands at ${another}`));
});

test("a checkout that changes a file of packages/proof-editor, the page's sources, is refused", async () => {
  const checked = checkout();
  await expectTimed(checked);
  writeFileSync(
    join(checked.repo, "packages/proof-editor/src/carry.ts"),
    "export const carry = 2;\n"
  );
  expect(await runOn(checked)).toEqual(
    refused(
      checked,
      "its checkout changes packages/proof-editor ( M packages/proof-editor/src/carry.ts)"
    )
  );
});

test("a checkout that marks an entry of packages/proof-editor assume-unchanged or skip-worktree, so that git status reads no edit of it, is refused", async () => {
  for (const [bit, file, tag] of [
    ["--assume-unchanged", "packages/proof-editor/src/carry.ts", "h"],
    ["--skip-worktree", PAGE_IN_CHECKOUT, "S"],
  ] as const) {
    const checked = checkout();
    await expectTimed(checked);
    checked.git("update-index", bit, file);
    writeFileSync(join(checked.repo, file), "export const edited = 2;\n");
    expect(checked.git("status", "--porcelain")).toBe("");
    expect(await runOn(checked)).toEqual(
      refused(
        checked,
        `its checkout hides entries of packages/proof-editor from git status (${tag} ${file})`
      )
    );
  }
});

test("a baseline that names no file is refused with exit 2, where the checkout's page is timed", async () => {
  const checked = checkout();
  await expectTimed(checked);
  const missing = { ...checked, page: join(checked.repo, "packages/proof-editor/tests/none.ts") };
  expect(await runOn(missing)).toEqual(refused(missing, "no file resolves from it (ENOENT)"));
});

test("a file of the checkout other than packages/proof-editor/tests/carry-timing-page.ts is refused, though it holds the same page", async () => {
  const checked = checkout();
  await expectTimed(checked);
  const other = { ...checked, page: join(checked.repo, "tests/carry-timing-page.ts") };
  expect(await runOn(other)).toEqual(
    refused(other, `it is ${realpathSync(other.page)}, not its checkout's ${PAGE_IN_CHECKOUT}`)
  );
});

test("c04d7c22's page is timed from the real path the check resolved: a baseline named through a link that is retargeted to another file after the check, before the first build, still times the file checked, and the line names that file", async () => {
  const checked = checkout();
  const link = join(dirname(checked.repo), "carry-timing-page.ts");
  const elsewhere = join(dirname(checked.repo), "elsewhere.ts");
  symlinkSync(checked.page, link);
  writeFileSync(elsewhere, "export const page = 2;\n");
  const head = measurer(() => flat((name) => E2_GATES[name]));
  const c04d = measurer(() => flat((name) => C04D_E2_MEDIANS[name]));
  const built: string[] = [];
  const { code, stdout } = await run(pod(C2D_NODE), {
    baseline: {
      commit: checked.commit,
      env: checked.env,
      // The run makes its measurer between the check and the first build, so the link moves here.
      measure: (path) => {
        rmSync(link);
        symlinkSync(elsewhere, link);
        return () => {
          built.push(readFileSync(path, "utf8"));
          return c04d.measure();
        };
      },
      page: link,
    },
    head: head.measure,
  });
  expect({ baseline: lineOf(stdout).baseline, built, code }).toEqual({
    baseline: { commit: checked.commit, path: realpathSync(checked.page) },
    built: Array.from({ length: PASSES }, () => readFileSync(checked.page, "utf8")),
    code: 0,
  });
});

test("c04d7c22's figures on c2d-highcpu are medians: with its runs in each pass and its passes in the run skewed so that their median, mean and slowest differ, each case's gate is the e2 gate times the median of c04d7c22's per-pass medians over its e2 median, and each pass's slowest gate is from that pass's median; the line records its runs as each pass measured them", async () => {
  // Over half of each pass's runs at its median and the rest at twice it, and loads across the
  // passes whose median is 1, mean 1.3 and slowest 2, the middle pass the slowest.
  const loads = [1, 1.5, 2, 1, 1];
  const c04d = (name: string) => C04D_E2_MEDIANS[name] * 0.2;
  const skewed = (name: string, gate: "alignment" | "plan", load: number) => {
    const count = gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS;
    return [
      ...runs((count - 1) / 2, c04d(name) * load * 2),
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
