import { afterEach, expect, jest, test } from "bun:test";
import type { AgentStreamSubagent } from "@legion/contracts";
import { cleanup, render, screen } from "@testing-library/react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { PinnedSubagents } from "./ActivityPane";

afterEach(cleanup);

function child(id: string, fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return { id, state: "running", title: `Task ${id}`, toolCallId: "t1", ...fields };
}

/** The time each pinned row draws, in the list's order. */
function times(): string[] {
  return screen
    .getAllByTestId("agent-pinned-subagent")
    .map((row) => row.querySelector(".tabular-nums")?.textContent ?? "");
}

// A running child's time is live: the list's one clock moves it each second, whatever frames
// come, and stops once none of the children it shows runs.
test("a running subagent's pinned time moves each second on the list's one clock, which stops once none of its subagents runs", async () => {
  jest.useFakeTimers();
  try {
    const started = Date.now() - 5_000;
    const running = [child("A", { startedAt: started }), child("B", { startedAt: started })];
    const view = render(
      <PinnedSubagents foldFinished={false} frame={{ subagents: running }} onOpen={() => {}} />
    );
    expect(times()).toEqual(["5s", "5s"]);
    // One clock for the list, not one for each running row.
    expect(jest.getTimerCount()).toBe(1);
    await tick(2_000);
    expect(times()).toEqual(["7s", "7s"]);

    const ended = running.map((each) => ({
      ...each,
      endedAt: started + 6_000,
      state: "completed" as const,
    }));
    view.rerender(
      <PinnedSubagents foldFinished={false} frame={{ subagents: ended }} onOpen={() => {}} />
    );
    expect(times()).toEqual(["6s", "6s"]);
    expect(jest.getTimerCount()).toBe(0);
  } finally {
    realClock();
  }
});
