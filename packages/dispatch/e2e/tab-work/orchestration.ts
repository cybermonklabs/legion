import { HANG_PROBE_MS, type RunStop, withinBound } from "./bounds";
import type { TabWorkPage } from "./pages";

/** One cleanup operation, attributed only where it closes one measured page's capture. */
export interface CleanupCall {
  readonly what: string;
  readonly page: TabWorkPage | null;
  readonly close: () => Promise<unknown>;
}

/** The row's measured calls and the finalization that must run even when one of them fails. */
interface MeasuredRun {
  readonly measure: () => Promise<void>;
  readonly at: () => Omit<RunStop, "error">;
  readonly stopped: (stop: RunStop) => void;
  readonly prepareCleanup: () => void;
  readonly cleanup: () => readonly CleanupCall[];
  readonly cleanupMs: number;
  readonly finalize: () => Promise<void>;
  readonly diagnose: (line: string) => void;
}

/** Stops at the first measurement or cleanup failure, then attempts each remaining close once on
 *  its own bound. Report writing is outside the catch: a filesystem failure must still throw. */
export async function completeMeasuredRun(run: MeasuredRun): Promise<void> {
  let stopped = false;
  const recordStop = (error: unknown, at: Omit<RunStop, "error">) => {
    stopped = true;
    const message = error instanceof Error ? error.message : String(error);
    const stop: RunStop = { ...at, error: message.split("\n", 1)[0] ?? "" };
    run.stopped(stop);
    run.diagnose(
      `the run stopped at ${stop.where} during ${stop.what}:\n${error instanceof Error ? (error.stack ?? message) : message}`
    );
  };
  try {
    await run.measure();
  } catch (error) {
    recordStop(error, run.at());
  }
  try {
    run.prepareCleanup();
  } catch (error) {
    if (!stopped) recordStop(error, run.at());
    else run.diagnose(`preparing cleanup: ${String(error)}`);
  }
  for (const call of run.cleanup()) {
    try {
      if (!(await withinBound(call.close(), run.cleanupMs)).settled) {
        throw new Error(
          `${call.what}: the close had no answer in ${run.cleanupMs / 1000} s; it is not awaited again`
        );
      }
    } catch (error) {
      if (!stopped) recordStop(error, { ...run.at(), page: call.page, what: call.what });
      else {
        run.diagnose(
          `${call.what}: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}`
        );
      }
    }
  }
  await run.finalize();
}

/** Waits on the original call, never repeating it. Once the bound passes, only an unanswered
 *  page probe loses a tab. Responsive probes with no call answer stop the run, with no page
 *  attributed. The row supplies the unchanged load bound. */
export async function boundedTabCall<T>(
  what: string,
  call: Promise<T>,
  ms: number,
  loseHung: (what: string) => Promise<number>
): Promise<T> {
  for (;;) {
    const waited = await withinBound(call, ms);
    if (waited.settled) return waited.value;
    if ((await loseHung(what)) === 0) {
      const late = await withinBound(call, 0);
      if (late.settled) return late.value;
      throw new Error(
        `${what}: no answer in ${ms / 1000} s, and every tab the context holds open answered a probe in ${HANG_PROBE_MS / 1000} s`
      );
    }
  }
}
