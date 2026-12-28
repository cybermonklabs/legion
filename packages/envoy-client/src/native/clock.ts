/** The clock of the native library. No other module of `src/native/` reads the time or sets a timer,
 *  so a test can move all of it. */
export interface NativeClock {
  /** Milliseconds since the Unix epoch, never less than before while the process runs. */
  now(): number;
  /** Calls `run` once, not before `ms` milliseconds have passed or the longest wait that a timer can
   *  hold. The returned function cancels it. */
  setTimer(ms: number, run: () => void): () => void;
}

/** setTimeout keeps its delay in 31 bits, and runs a longer one at once. */
const TIMER_MAX_MS = 2 ** 31 - 1;

export const systemClock: NativeClock = {
  now: () => performance.timeOrigin + performance.now(),
  setTimer: (ms, run) => {
    const timer = setTimeout(run, Math.min(Math.max(ms, 0), TIMER_MAX_MS));
    return () => clearTimeout(timer);
  },
};
