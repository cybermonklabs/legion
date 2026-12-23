import { expect, jest, test } from "bun:test";
import type { PendingState } from "@legion/proof-editor/transport";

import { createPendingWaiter, type PendingWaiter } from "./pending-waiter";

const DOCUMENT = "artifact-1";

const nothingPending: PendingState = {
  count: 0,
  readOnly: false,
  kept: 0,
  stored: true,
};

async function onFakeClock(body: () => Promise<void>): Promise<void> {
  jest.useFakeTimers();
  try {
    await body();
  } finally {
    jest.useRealTimers();
  }
}

async function settle(): Promise<void> {
  for (let turn = 0; turn < 10; turn += 1) await Promise.resolve();
}

function waitFor(waiter: PendingWaiter, timeoutMs = 5_000) {
  const state = { answered: false };
  void waiter.whenSent(DOCUMENT, timeoutMs).then(() => {
    state.answered = true;
  });
  return state;
}

test("the report that answers a wait is one taken after it begins", async () => {
  await onFakeClock(async () => {
    const waiter = createPendingWaiter();
    waiter.report(DOCUMENT, nothingPending);

    const waiting = waitFor(waiter);
    await settle();
    expect(waiting.answered).toBe(false);

    waiter.report(DOCUMENT, nothingPending);
    await settle();
    expect(waiting.answered).toBe(true);
  });
});

test("a report with rows pending, or one a read-only admission cannot send, answers nothing", async () => {
  await onFakeClock(async () => {
    const waiter = createPendingWaiter();
    const waiting = waitFor(waiter);

    waiter.report(DOCUMENT, { ...nothingPending, count: 2 });
    waiter.report(DOCUMENT, { ...nothingPending, count: 1, readOnly: true });
    await settle();
    expect(waiting.answered).toBe(false);

    waiter.report(DOCUMENT, nothingPending);
    await settle();
    expect(waiting.answered).toBe(true);
  });
});

test("a report of another document does not answer a wait on this one", async () => {
  await onFakeClock(async () => {
    const waiter = createPendingWaiter();
    const waiting = waitFor(waiter);

    waiter.report("artifact-2", nothingPending);
    await settle();
    expect(waiting.answered).toBe(false);

    waiter.report(DOCUMENT, nothingPending);
    await settle();
    expect(waiting.answered).toBe(true);
  });
});

test("the bound ends a wait nothing reports", async () => {
  await onFakeClock(async () => {
    const waiter = createPendingWaiter();
    const waiting = waitFor(waiter, 5_000);

    jest.advanceTimersByTime(4_999);
    await settle();
    expect(waiting.answered).toBe(false);

    jest.advanceTimersByTime(1);
    await settle();
    expect(waiting.answered).toBe(true);

    waiter.report(DOCUMENT, nothingPending);
  });
});
