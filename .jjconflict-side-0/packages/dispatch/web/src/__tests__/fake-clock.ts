import { jest } from "bun:test";
import {
  turn as realTurn,
  type TurnsUntilOptions,
  turnsUntil,
} from "@legion/test-fixtures/fake-clock";
import { act } from "@testing-library/react";

export async function tick(ms: number, step = 500): Promise<void> {
  if (step <= 0) throw new RangeError("tick's step must be above zero; use jump for a single jump");
  for (let left = ms; left > 0; left -= step) await round(Math.min(step, left));
  await round(0);
}

async function round(ms: number): Promise<void> {
  await act(async () => {
    jest.advanceTimersByTime(ms);
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
  });
}

export async function jump(ms: number): Promise<void> {
  await tick(ms, Math.max(ms, 1));
}

export function realClock(): void {
  act(() => jest.advanceTimersByTime(1));
  jest.useRealTimers();
}

export async function settle(): Promise<void> {
  for (let turn = 0; turn < 30; turn += 1) await Promise.resolve();
}

export async function onRealTurns(
  done: () => boolean,
  what: string,
  options: Pick<TurnsUntilOptions, "each" | "state"> = {}
): Promise<void> {
  await turnsUntil(what, done, { ...options, turn: () => act(realTurn) });
}

export async function onFakeClock(body: () => Promise<void>): Promise<void> {
  jest.useFakeTimers();
  try {
    await body();
  } finally {
    realClock();
  }
}
