import { jest } from "bun:test";
import { NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";

export interface RetryWaits {
  readonly ended: () => boolean;
  readonly waiting: (fromMs: number, toMs: number) => boolean;
}

export async function withRetryWaits<T>(
  fetchImpl: typeof fetch,
  call: (fetchImpl: typeof fetch) => Promise<T>,
  drive: (waits: RetryWaits) => Promise<void>
): Promise<T> {
  jest.useFakeTimers();
  const faked = globalThis.setTimeout;
  const delays: number[] = [];
  globalThis.setTimeout = ((handler: TimerHandler, delay?: number, ...rest: unknown[]) => {
    delays.push(delay ?? 0);
    return faked(handler, delay, ...rest);
  }) as unknown as typeof setTimeout;
  let inFlight = 0;
  const counted = (async (input: RequestInfo | URL, init?: RequestInit) => {
    inFlight += 1;
    try {
      return await fetchImpl(input, init);
    } finally {
      inFlight -= 1;
    }
  }) as typeof fetch;
  try {
    let ended = false;
    const running = call(counted);
    const end = (): void => {
      ended = true;
    };
    running.then(end, end);
    await drive({
      ended: () => ended,
      waiting: (fromMs, toMs) =>
        inFlight === 0 && delays.some((delay) => fromMs <= delay && delay <= toMs),
    });
    await turnsUntil("the command to end", () => ended);
    return await running;
  } finally {
    globalThis.setTimeout = faked;
    jest.useRealTimers();
  }
}

export async function moveNoRouteWaits(waits: RetryWaits, attempts: () => number): Promise<void> {
  for (const [index, delay] of NO_ROUTE_RETRY_DELAYS_MS.entries()) {
    await turnsUntil(
      `the client waiting to ask again after its failed request ${index + 1}`,
      () => waits.ended() || (attempts() === index + 1 && waits.waiting(delay * 0.75, delay * 1.25))
    );
    jest.advanceTimersByTime(delay * 1.25);
  }
}
