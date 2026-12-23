import { afterAll, describe, jest, test } from "bun:test";
import { act, render } from "@testing-library/react";
import type { ComponentType } from "react";

import { relativeTimeLabel } from "../features/refs/relative-time";
import { resetTimestampTick, TICK_INTERVAL_MS, Timestamp } from "../features/refs/Timestamp";
import { quietConsoleError } from "./act-warnings";
import { type HeldCount, heldCount, useHeldCount } from "./held-count";

const startedWith = new Map<string, string[]>();

function freshTimestampTicks(): boolean {
  jest.useFakeTimers();
  const at = new Date(Date.now() - 45_000);
  const view = render(<Timestamp at={at.toISOString()} />);
  try {
    act(() => {
      jest.advanceTimersByTime(TICK_INTERVAL_MS + 1);
    });
    return view.container.textContent === relativeTimeLabel(at, Date.now());
  } finally {
    view.unmount();
    resetTimestampTick();
    jest.useRealTimers();
  }
}

function leftBehind(): string[] {
  const found: string[] = [];
  if (jest.isFakeTimers()) found.push("a fake clock installed");
  if ("mock" in console.error) found.push("console.error a spy");
  if (!freshTimestampTicks()) found.push("a fresh <Timestamp> that did not tick");
  return found;
}

function row(name: string, body: () => Promise<void> | void): void {
  test(name, async () => {
    const found = leftBehind();
    if (found.length > 0) startedWith.set(name, found);
    await body();
  });
}

function CountOneRowLeaves({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

function CountAnotherRowLeaves({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

async function leaveEverything(
  path: string,
  Count: ComponentType<{ held: HeldCount }>
): Promise<void> {
  await fetch(path);
  const held = heldCount();
  render(<Count held={held} />);
  quietConsoleError();
  held.set(1);
  jest.useFakeTimers();
  render(<Timestamp at={new Date().toISOString()} />);
}

describe("rows that leave everything the preload puts back", () => {
  row("one fails on its request and its act message in one report", () =>
    leaveEverything("/api/v1/nothing-answers/one", CountOneRowLeaves)
  );
  row("another fails on its request and its act message in one report", () =>
    leaveEverything("/api/v1/nothing-answers/another", CountAnotherRowLeaves)
  );
});

row("a row that leaves nothing passes", () => {});

afterAll(() => {
  if (startedWith.size > 0) {
    const rows = [...startedWith].map(([name, found]) => `${name} (${found.join(", ")})`);
    throw new Error(`rows started with what an earlier row left: ${rows.join("; ")}`);
  }
});
