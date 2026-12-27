import { beforeEach } from "bun:test";
import { runInNewContext } from "node:vm";

const SECOND_MS = 1_000;
const RUNNING_ROWS = Symbol.for("legion.runningRowTitles");

const realNow = runInNewContext("() => Date.now()") as () => number;
const alarmCell = new Int32Array(new SharedArrayBuffer(4));

function targetEnd(): number | undefined {
  const end = process.env.LEGION_DEADLINE_END;
  if (end === undefined || end === "") return undefined;
  if (!/^[0-9]+$/.test(end)) {
    throw new Error(
      `LEGION_DEADLINE_END is ${JSON.stringify(end)}, not the whole epoch seconds that ` +
        "bazel/sh/deadline.sh or bazel/bun/runner.sh exports as the end of the target's budget"
    );
  }
  return Number(end) * 1_000;
}

function afterRealTime(ms: number, act: () => void): void {
  void Promise.resolve(Atomics.waitAsync(alarmCell, 0, 0, ms).value).then(act);
}

function holdRowsTo(end: number): void {
  const shared = globalThis as { [RUNNING_ROWS]?: Set<{ readonly title: string }> };
  shared[RUNNING_ROWS] ??= new Set();
  const runningRows = shared[RUNNING_ROWS];

  beforeEach(() => {
    if (realNow() >= end) {
      throw new Error(
        "this row started after the end of the target's budget (LEGION_DEADLINE_END), so it was not run"
      );
    }
  });

  afterRealTime(Math.max(0, end - realNow()) + SECOND_MS, () => {
    const isParallelWorker = process.env.BUN_TEST_WORKER_ID !== undefined;
    if (isParallelWorker) afterRealTime(SECOND_MS, () => process.exit(1));
    throw new Error(
      runningRows.size === 0
        ? "no row's body was running 1 s after the target's end: a hook or the clean-up still runs"
        : `still running 1 s after the target's end: ${Array.from(runningRows, (row) => row.title).join(", ")}`
    );
  });
}

const end = targetEnd();
if (end !== undefined) holdRowsTo(end);
