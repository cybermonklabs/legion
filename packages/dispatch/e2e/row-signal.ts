/** The signal of the row whose work is running, for a spec whose hook runs several rows' work at
 *  once in one process (e2e/update-refused.multiprocess.e2e.ts). Each row's work runs inside
 *  `withRowSignal`, and every request helper a row's work reaches (`request` in e2e/api.ts,
 *  `processRequest` in e2e/process-hooks.ts) reads `rowSignal`, so a call nested any depth below
 *  the row ends when the row stops, with no parameter that a call site could leave out. Outside
 *  such a row there is no signal, and the helpers act as they always did. */
import { AsyncLocalStorage } from "node:async_hooks";

const rows = new AsyncLocalStorage<AbortSignal>();

/** Runs `work` as one row's: every `rowSignal` read inside it, through every await and callback
 *  it starts, answers `signal`. */
export function withRowSignal<T>(signal: AbortSignal, work: () => Promise<T>): Promise<T> {
  return rows.run(signal, work);
}

/** The signal of the row whose work this is, or undefined outside one. */
export function rowSignal(): AbortSignal | undefined {
  return rows.getStore();
}

/** Throws the row's stop reason once its row has stopped: the first statement of a poll body that
 *  makes no request, so the poll ends at the stop rather than at its own timeout. */
export function throwIfRowStopped(): void {
  rows.getStore()?.throwIfAborted();
}

/** `work`, or the stop of `signal`'s row, whichever comes first. Only this wait ends at the stop:
 *  `work` itself is shared, and goes on for whoever else waits on it. */
export function untilRowStops<T>(work: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return work;
  signal.throwIfAborted();
  const { promise, reject } = Promise.withResolvers<never>();
  const stop = () => reject(signal.reason);
  signal.addEventListener("abort", stop, { once: true });
  return Promise.race([work, promise]).finally(() => signal.removeEventListener("abort", stop));
}
