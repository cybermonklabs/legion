import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { act } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type Bar, give, openBar, runView, startRun } from "./plan-bar-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const RECONNECTING = "Reconnecting…";

function lostLine(): string | undefined {
  return runView().querySelector("[data-plan-lost]")?.textContent ?? undefined;
}

async function dropStream(bar: Bar): Promise<void> {
  const stream = bar.streams.filter((one) => one.path === "/api/v2/going-runs/run-1/events").at(-1);
  if (stream === undefined) throw new Error("no stream reads run-1");
  await act(async () => stream.drop());
}

test("a stream that drops for a second and comes back says nothing, and the steps carry on", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await dropStream(bar);
    await tick(1000, 100);
    expect(lostLine()).toBeUndefined();
    await give(bar, "run-1", "call", { label: "Read DEMO-16" });
    await tick(3000, 100);
    expect(lostLine()).toBeUndefined();
    expect(runView().textContent).toContain("Read DEMO-16");
  } finally {
    bar.restore();
  }
});

test("a stream gone for 3 s says Reconnecting… under the steps, and its first frame takes the line away", async () => {
  const bar = openBar();
  try {
    await startRun(bar);
    await give(bar, "run-1", "call", { label: "Read DEMO-15" });
    await dropStream(bar);
    await tick(1900, 100);
    expect(lostLine()).toBeUndefined();
    await tick(1100, 100);
    expect(lostLine()).toBe(RECONNECTING);
    expect(runView().textContent).toContain("Read DEMO-15");
    await give(bar, "run-1", "call", { label: "Read DEMO-16" });
    expect(lostLine()).toBeUndefined();
    expect(runView().textContent).toContain("Read DEMO-16");
  } finally {
    bar.restore();
  }
});
