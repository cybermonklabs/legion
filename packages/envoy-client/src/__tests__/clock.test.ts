import { expect, spyOn, test } from "bun:test";
import { setImmediate as turn } from "node:timers/promises";
import type { NativeClock } from "../native/clock";
import * as timers from "../native/clock";
import { settledWithin } from "../registration-lane";

function timerStandIn() {
  let due: { ms: number; run: () => void; keepsAlive?: boolean } | undefined;
  const clock: NativeClock = {
    now: () => 0,
    setTimer(ms, run, options) {
      due = { ms, run, keepsAlive: options?.keepsAlive };
      return () => {
        due = undefined;
      };
    },
  };
  return {
    clock,
    pending: () => due,
    fire: () => {
      const timer = due;
      due = undefined;
      timer?.run();
    },
  };
}

test("an unref'd clock timer lets the process exit", () => {
  const timeout = spyOn(globalThis, "setTimeout");
  const cancel = timers.systemClock.setTimer(60_000, () => undefined, { keepsAlive: false });
  try {
    const handle = timeout.mock.results.at(-1)?.value as ReturnType<typeof setTimeout> | undefined;
    expect(handle?.hasRef()).toBe(false);
  } finally {
    cancel();
    timeout.mockRestore();
  }
});

test("an aborted clock delay rejects with the caller's reason and clears its timer", async () => {
  expect(typeof timers.clockDelay).toBe("function");
  const { clock, pending } = timerStandIn();
  const controller = new AbortController();
  const reason = new Error("the owner ended");
  const waiting = timers.clockDelay(clock, 100, { signal: controller.signal });
  expect(pending()?.ms).toBe(100);
  controller.abort(reason);
  await expect(waiting).rejects.toBe(reason);
  expect(pending()).toBeUndefined();
});

test("a clock timeout uses TimeoutError and never keeps the process alive", () => {
  expect(typeof timers.clockTimeout).toBe("function");
  const { clock, pending, fire } = timerStandIn();
  const signal = timers.clockTimeout(clock, 100);
  expect(signal.aborted).toBe(false);
  expect(pending()).toMatchObject({ ms: 100, keepsAlive: false });
  fire();
  expect(signal.reason).toBeInstanceOf(DOMException);
  expect(signal.reason.name).toBe("TimeoutError");
});

test("cancelling a repeating timer inside its callback prevents rearming", () => {
  expect(typeof timers.clockEvery).toBe("function");
  const { clock, pending, fire } = timerStandIn();
  let ticks = 0;
  const cancel = timers.clockEvery(clock, 100, () => {
    ticks += 1;
    if (ticks === 2) cancel();
  });
  fire();
  expect(pending()?.ms).toBe(100);
  fire();
  expect(ticks).toBe(2);
  expect(pending()).toBeUndefined();
});

test("settledWithin stops waiting at the clock deadline and leaves the work alone", async () => {
  const { clock, pending, fire } = timerStandIn();
  const work = Promise.withResolvers<void>();
  let finished = false;
  const waiting = settledWithin(work.promise, 10_000, clock).then(() => {
    finished = true;
  });
  expect(pending()?.ms).toBe(10_000);
  await turn();
  expect(finished).toBe(false);
  fire();
  await waiting;
  expect(finished).toBe(true);
  work.resolve();
});

test("aborting the wait, or finishing the work, cancels its pending bound", async () => {
  for (const end of ["work", "signal"]) {
    const { clock, pending } = timerStandIn();
    const work = Promise.withResolvers<void>();
    const cancel = new AbortController();
    const waiting = settledWithin(work.promise, 10_000, clock, { signal: cancel.signal });
    expect(pending()?.ms).toBe(10_000);
    if (end === "work") work.resolve();
    else cancel.abort();
    await waiting;
    expect(pending()).toBeUndefined();
    work.resolve();
  }
});
