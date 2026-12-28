import { beforeEach } from "bun:test";
import { alarmAfter, realNow, targetEndAt } from "../../packages/test-fixtures/src/deadline.ts";

const SECOND_MS = 1_000;
const RUNNING_ROWS = Symbol.for("legion.runningRowTitles");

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

  void alarmAfter(Math.max(0, end - realNow()) + SECOND_MS).reached.then(() => {
    const message =
      runningRows.size === 0
        ? "no row's body was running 1 s after the target's end: a hook or the clean-up still runs"
        : `still running 1 s after the target's end: ${Array.from(runningRows, (row) => row.title).join(", ")}`;
    process.exitCode = 1;
    process.stderr.write(`row-alarm: ${message}\n`);
    void alarmAfter(SECOND_MS).reached.then(() => process.exit(1));
    throw new Error(message);
  });
}

const end = targetEndAt();
if (end !== undefined) holdRowsTo(end);
