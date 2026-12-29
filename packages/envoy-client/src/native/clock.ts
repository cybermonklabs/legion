export interface NativeClock {
  now(): number;
  setTimer(ms: number, run: () => void): () => void;
}

const TIMER_MAX_MS = 2 ** 31 - 1;

export const systemClock: NativeClock = {
  now: () => performance.timeOrigin + performance.now(),
  setTimer: (ms, run) => {
    const timer = setTimeout(run, Math.min(Math.max(ms, 0), TIMER_MAX_MS));
    return () => clearTimeout(timer);
  },
};
