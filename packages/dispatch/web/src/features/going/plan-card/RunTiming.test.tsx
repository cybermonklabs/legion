import { expect, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";
import * as rum from "../../../lib/rum";
import { TIMING_MARK } from "../../../lib/timing-contract";
import type { RunModel } from "./PlanCard";
import { passTiming, pressTiming, RunTiming, takeTiming } from "./RunTiming";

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
