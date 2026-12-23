import { afterEach, expect, jest, test } from "bun:test";
import type { AgentStreamSubagent } from "@legion/contracts";
import { cleanup, render, screen } from "@testing-library/react";

import { realClock, tick } from "../../__tests__/fake-clock";
import {
  ACTIVITY_PANE_FITS_PX,
  ActivityPane,
  activityCounts,
  PinnedSubagents,
} from "./ActivityPane";
import type { AgentStreamSubagentsFrame } from "./conversation";
import { subagentCounts, subagentsWords } from "./plan-subagents";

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

// "N running" counts the subagents that run: those the frame lists as running, not those still
// pending or ended, and those it left out with no recorded end, which it says to count as running.
test("the pane's header and the subagents pill count as running those listed running and those left out that the frame counts so, never a pending one", () => {
  const frame: AgentStreamSubagentsFrame = {
    kind: "subagents",
    omitted: 3,
    runningOmitted: 1,
    seq: 1,
    subagents: [child("A"), child("B", { state: "pending" }), child("C", { state: "completed" })],
    v: 1,
  };
  expect(activityCounts(undefined, frame)).toBe("2 running");
  expect(subagentsWords(subagentCounts(frame))).toBe("6 subagents · 2 running");
});

// A subagent's state is one mark and one word, the same pair wherever the view shows it, and each
// state has a mark of its own.
test("each subagent state draws a mark of its own beside its word", () => {
  const states = ["pending", "running", "completed", "failed", "incomplete"] as const;
  render(
    <PinnedSubagents
      foldFinished={false}
      frame={{ subagents: states.map((state) => child(state, { state })) }}
      onOpen={() => {}}
    />
  );
  const drawn = screen.getAllByTestId("agent-subagent-state").map((state) => ({
    mark: state.querySelector("svg")?.innerHTML,
    state: state.dataset.state,
    word: state.textContent,
  }));
  expect(drawn.map(({ state, word }) => [state, word])).toEqual([
    ["pending", "pending"],
    ["running", "running"],
    ["completed", "done"],
    ["failed", "failed"],
    ["incomplete", "incomplete"],
  ]);
  expect(new Set(drawn.map(({ mark }) => mark)).size).toBe(states.length);
});

// The pane's container query and `useDrawnAtLeast`'s width are written apart, Tailwind reading a
// class only as written whole, and must name one width, or for a range of views the pane and the
// pills would both be gone or both stand.
test("the pane's container query takes it away below the width the view reads for it", () => {
  render(
    <ActivityPane
      handOff={() => {}}
      onClose={() => {}}
      onOpenSubagent={() => {}}
      plan={undefined}
      subagents={undefined}
    />
  );
  expect(screen.getByTestId("agent-activity-pane")).toHaveClass(
    `@max-[${ACTIVITY_PANE_FITS_PX}px]:hidden`
  );
});
