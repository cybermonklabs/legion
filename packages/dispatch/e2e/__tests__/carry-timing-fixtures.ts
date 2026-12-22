/** The fixtures of the tests of `e2e/tools/carry-timing.ts`. Two files use them, one concern each:
 *  `carry-timing.test.ts` (the gates, the pod and browser a run accepts, and the cases the page
 *  times) and `carry-timing-provenance.test.ts` (the page a paired run takes as c04d7c22's: the
 *  main block's mapping of `CARRY_TIMING_BASELINE`, and what `baselineProvenance` refuses).
 *  `bun test` collects only `*.test.ts` and its kin, so this module runs nowhere of its own. */

import { expect } from "bun:test";
import { realpathSync } from "node:fs";
import { join } from "node:path";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

import {
  ALIGNMENT_GATE_MS,
  ALIGNMENT_RUNS,
  type Baseline,
  C04D_E2_MEDIANS,
  CASES,
  CONTROL_RUNS,
  type CollectedPass,
  E2_GATES,
  type Measurement,
  PASSES,
  type Pass,
  PLAN_RUNS,
  type Pod,
  run,
} from "../tools/carry-timing";
import { committed, gitIn } from "./committed-tree";

/** Names of an e2-standard-32, an e2-highmem-16, a c2d-highcpu, a c2d-highmem, a c2d-standard and
 *  an e2-medium node, in the form GKE gives a node of a pool it made itself, and one of a pool
 *  whose name holds a hash and no machine type, with placeholders for the cluster name and the
 *  hash. */
export const STANDARD_NODE = "gk3-example-cluster-nap-e2-standard--nodehash-bdhv";
export const HIGHMEM_NODE = "gk3-example-cluster-nap-e2-highmem-1-nodehash-vhnr";
export const C2D_NODE = "gk3-example-cluster-nap-c2d-highcpu--nodehash-wbzj";
export const C2D_HIGHMEM_NODE = "gk3-example-cluster-nap-c2d-highmem--nodehash-z84v";
export const C2D_STANDARD_NODE = "gk3-example-cluster-nap-c2d-standard--nodehash-k3mq";
export const E2_MEDIUM_NODE = "gk3-example-cluster-nap-e2-medium-nodehash-p7rt";
export const UNKNOWN_NODE = "gk3-example-cluster-nap-nodehash-q2wd";
/** A c2d-highcpu-112 node, whose name GKE cut to `c2d-highcp`. */
export const CUT_C2D_NODE = "gk3-example-cluster-nap-c2d-highcp-1-nodehash-mcfl";

/** A pod on `node` with the CPU request and limit, in millicores, and the architecture of the Job
 *  the e2 gates were measured in, written out so that the rows hold the tool to them, a cgroup
 *  that enforces that limit and a metadata server that does not answer, and `changes` over
 *  them. */
export function pod(node: string, changes: Partial<Omit<Pod, "node">> = {}): Pod {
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

/** Where c04d7c22's checkout holds the page, written out so that the rows hold the tool to it. */
export const PAGE_IN_CHECKOUT = "packages/proof-editor/tests/carry-timing-page.ts";

/** `count` runs that each take `ms`. */
export function runs(count: number, ms: number): number[] {
  return Array.from({ length: count }, () => ms);
}

/** A pass where each case's runs are what `timesOf` gives for its name and gate kind. */
export function pass(
  timesOf: (name: string, gate: "alignment" | "plan") => readonly number[]
): Pass {
  return new Map(CASES.map(({ gate, name }) => [name, { sizes: {}, times: timesOf(name, gate) }]));
}

/** A pass where every run of each case takes `ms(name)`, at the case's count of runs. */
export function flat(ms: (name: string) => number): Pass {
  return pass((name, gate) => runs(gate === "alignment" ? ALIGNMENT_RUNS : PLAN_RUNS, ms(name)));
}

/** The collected-answer case at `ms` a run and its control at `controlMs`, at their counts of runs. */
export function collectedAt(ms: number, controlMs: number): CollectedPass {
  return {
    case: { sizes: {}, times: runs(ALIGNMENT_RUNS, ms) },
    control: { sizes: {}, times: runs(CONTROL_RUNS, controlMs) },
  };
}

/** A collected-answer case within its gate wherever a row's c04d7c22 scales it, at most to a
 *  fifth, and its control over the unscaled gate. */
const COLLECTED_WITHIN = collectedAt(1, ALIGNMENT_GATE_MS * 10);

/** A measurer of `passes`, one each call, counting its calls, in a browser that sees `cores`
 *  cores, the e2 gates' 8 unless a row names others, with the collected-answer case `collected`
 *  gives for the call. */
export function measurer(
  passes: (call: number) => Pass,
  cores = 8,
  collected: (call: number) => CollectedPass | undefined = () => COLLECTED_WITHIN
) {
  const calls = { count: 0 };
  const measure = async (): Promise<Measurement> => {
    const call = calls.count++;
    const timed = collected(call);
    return {
      browser: "chromium 0",
      ...(timed === undefined ? {} : { collected: timed }),
      machine: { hardwareConcurrency: cores, userAgent: "test" },
      pass: passes(call),
    };
  };
  return { calls, measure };
}

/** The line a run printed. */
export function lineOf(stdout: readonly string[]) {
  expect(stdout).toHaveLength(1);
  return JSON.parse(stdout[0].replace(/^CARRY-TIMING /, ""));
}

/** The maker of a test file's checkouts, each in a directory of `scratch`, the file's own
 *  `temporaryDirectories`: a checkout of its own laid out as c04d7c22's is for the tool, the page
 *  at its place, a source of packages/proof-editor, and a copy of the page outside that package,
 *  committed at a commit no row can choose, which a row expects as the page's. git runs there in
 *  `env` (`gitIn`), which a row hands the tool too. */
export function checkouts(scratch: TemporaryDirectoryMaker) {
  return () => {
    const repo = committed(scratch, {
      [PAGE_IN_CHECKOUT]: "export const page = 1;\n",
      "packages/proof-editor/src/carry.ts": "export const carry = 1;\n",
      "tests/carry-timing-page.ts": "export const page = 1;\n",
    });
    const { env, git } = gitIn(repo);
    return { commit: git("rev-parse", "HEAD"), env, git, page: join(repo, PAGE_IN_CHECKOUT), repo };
  };
}

/** The run in `on`, c2d-highcpu unless a row names another pod, handed `baseline` as c04d7c22's
 *  page, both pages measured at figures that pass in a browser that sees `cores` cores: what it
 *  answered, and how many passes of either page it timed. */
export async function runOn(baseline: Omit<Baseline, "measure">, on = pod(C2D_NODE), cores = 8) {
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
export async function expectTimed(baseline: Omit<Baseline, "measure">): Promise<void> {
  const { calls, code, stdout } = await runOn(baseline);
  expect({ baseline: lineOf(stdout).baseline, calls, code }).toEqual({
    baseline: { commit: baseline.commit, path: realpathSync(baseline.page) },
    calls: 2 * PASSES,
    code: 0,
  });
}

/** What `runOn` answers where it refuses for `reason` after timing `calls` passes, exit 2. */
export function notRun(reason: string, calls = 0) {
  return { calls, code: 2 as const, stderr: [`CARRY-TIMING not run: ${reason}`], stdout: [] };
}
