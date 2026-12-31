import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import * as rum from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import type { RunModel } from "./PlanCard";
import { passTiming, pressTiming, RunTiming, takeTiming, usePaintedWords } from "./RunTiming";

const WORKING = {
  failure: undefined,
  phase: "working",
  plan: undefined,
  steps: [],
} as unknown as RunModel;

test("a press passed to another view ends nothing when its first view closes, and ends with the view that took it", async () => {
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const marks = () =>
    mark.mock.calls.filter(([name]) => name === TIMING_MARK.modelAid).map(([, context]) => context);
  try {
    const press = pressTiming("ask", 0);
    const first = render(
      <RunTiming model={WORKING} press={press}>
        <p>the run in the bar</p>
      </RunTiming>
    );
    passTiming("run-1", press);
    first.unmount();
    await Promise.resolve();
    expect(marks()).toEqual([]);
    const taken = takeTiming("run-1");
    expect(taken).toBe(press);
    const second = render(
      <RunTiming model={WORKING} press={taken}>
        <p>the run in the panel</p>
      </RunTiming>
    );
    second.unmount();
    await Promise.resolve();
    expect(marks()).toEqual([{ aid: "bar-run", outcome: "abandoned" }]);
  } finally {
    mark.mockRestore();
  }
});

test("a run that ended done with a final reply not yet painted waits for that paint, not its end", () => {
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const now = spyOn(performance, "now").mockImplementation(() => 2_000);
  const marks = () =>
    mark.mock.calls.filter(([name]) => name === TIMING_MARK.modelAid).map(([, context]) => context);
  let paint: ((words: string, final: boolean) => void) | undefined;
  function Reply(): ReactNode {
    paint = usePaintedWords();
    return null;
  }
  const ended = {
    ...WORKING,
    answer: undefined,
    endReadAt: 1_500,
    phase: "question",
    reply: "Two are open.",
  } as unknown as RunModel;
  try {
    const view = render(
      <RunTiming model={ended} press={pressTiming("ask", 1_000)}>
        <Reply />
      </RunTiming>
    );
    expect(marks()).toEqual([]);
    act(() => paint?.("Two are open.", true));
    expect(marks()).toEqual([
      { aid: "bar-run", first_word_ms: 1_000, outcome: "shown", whole_ms: 1_000 },
    ]);
    view.unmount();
  } finally {
    mark.mockRestore();
    now.mockRestore();
  }
});

for (const line of ["ask", "do"]) {
  test(`a ${line} run that ended done with earlier words not yet painted waits for their paint`, () => {
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
    const clock = { now: 2_000 };
    const now = spyOn(performance, "now").mockImplementation(() => clock.now);
    const marks = () =>
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context);
    let paint: ((words: string, final: boolean) => void) | undefined;
    function Answer(): ReactNode {
      paint = usePaintedWords();
      return null;
    }
    const ended = {
      ...WORKING,
      answer: "Two are open.",
      endReadAt: 1_500,
      phase: "question",
      reply: undefined,
    } as unknown as RunModel;
    try {
      const view = render(
        <RunTiming model={ended} press={pressTiming(line, 1_000)}>
          <Answer />
        </RunTiming>
      );
      expect(marks()).toEqual([]);
      clock.now = 2_500;
      act(() => paint?.("Two are open.", false));
      expect(marks()).toEqual([
        line === "do"
          ? { aid: "bar-plan", outcome: "answered" }
          : { aid: "bar-run", first_word_ms: 1_500, outcome: "shown", whole_ms: 1_500 },
      ]);
      view.unmount();
    } finally {
      mark.mockRestore();
      now.mockRestore();
    }
  });
}
