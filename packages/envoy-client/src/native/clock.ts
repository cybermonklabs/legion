export interface TimerOptions {
  readonly keepsAlive?: boolean;
  readonly name?: string;
  readonly owner?: string;
}

export interface NativeClock {
  now(): number;
  setTimer(ms: number, run: () => void, options?: TimerOptions): () => void;
}

const TIMER_MAX_MS = 2 ** 31 - 1;

export const systemClock: NativeClock = {
  now: () => performance.timeOrigin + performance.now(),
  setTimer: (ms, run, options) => {
    const timer = setTimeout(run, Math.min(Math.max(ms, 0), TIMER_MAX_MS));
    if (options?.keepsAlive === false) timer.unref();
    return () => clearTimeout(timer);
  },
};

export const wallClock: NativeClock = {
  now: () => Date.now(),
  setTimer: systemClock.setTimer,
};

export async function clockDelay(
  clock: NativeClock,
  ms: number,
  options?: TimerOptions & { readonly signal?: AbortSignal }
): Promise<void> {
  const signal = options?.signal;
  signal?.throwIfAborted();
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const onAbort = () => reject(signal?.reason);
  const cancel = clock.setTimer(ms, resolve, options);
  signal?.addEventListener("abort", onAbort, { once: true });
  try {
    await promise;
  } finally {
    cancel();
    signal?.removeEventListener("abort", onAbort);
  }
}

export function clockEvery(
  clock: NativeClock,
  ms: number,
  run: () => void,
  options?: TimerOptions
): () => void {
  let stopped = false;
  const tick = (): void => {
    run();
    if (!stopped) cancel = clock.setTimer(ms, tick, options);
  };
  let cancel = clock.setTimer(ms, tick, options);
  return () => {
    stopped = true;
    cancel();
  };
}

export function clockTimeout(clock: NativeClock, ms: number, options?: TimerOptions): AbortSignal {
  const controller = new AbortController();
  clock.setTimer(
    ms,
    () => controller.abort(new DOMException("The operation timed out.", "TimeoutError")),
    {
      ...options,
      keepsAlive: false,
    }
  );
  return controller.signal;
}
