import { expect, test } from "bun:test";

import { STARTED_RUN, withRunFrame } from "./run-frames";

type Frame = readonly [string, unknown];

const call: Frame = ["call", { kind: "read", label: "Reading CORE-1", step: 2, tool: "read" }];
const tool: Frame = [
  "tool",
  { items: ["CORE-1"], kind: "read", label: "Read CORE-1", step: 2, tool: "read" },
];
const heading: Frame = [
  "reply",
  { labels: ["Reading CORE-1"], step: 1, text: "Checking the issue.", tools: ["read"] },
];
const answer: Frame = ["reply", { labels: [], step: 3, text: "The issue is open.", tools: [] }];

function framed(...frames: Frame[]) {
  return frames.reduce((run, [name, data]) => withRunFrame(run, name, data), STARTED_RUN);
}

test("a tool result and a late call or reply still name one step, not three", () => {
  const run = framed(tool, call, heading);
  expect(
    run.steps.map(({ header, items, label, running }) => [header, items, label, running])
  ).toEqual([["Checking the issue.", ["CORE-1"], "Read CORE-1", false]]);
  expect(run.replies).toEqual([]);
});

test("an end closes the turn and removes calls with no result", () => {
  const run = framed(call, answer, ["end", { offers: [], state: "done" }]);
  expect(run.steps).toEqual([]);
  expect(run.replies).toEqual(["The issue is open."]);
  expect(run.state).toBe("done");
});

test("a wait ends on the next reply and unknown frames leave it alone", () => {
  const until = "2026-12-20T00:00:01Z";
  const waiting = framed(["wait", { until }], ["new-frame", {}]);
  expect(waiting.waitingUntil).toBe(until);
  expect(withRunFrame(waiting, ...answer).waitingUntil).toBeUndefined();
});

test("an invalid end frame cannot complete a run", () => {
  const run = framed(answer, ["end", { state: "not-a-state" }]);
  expect(run.state).toBe("working");
  expect(run.end).toBeUndefined();
});
