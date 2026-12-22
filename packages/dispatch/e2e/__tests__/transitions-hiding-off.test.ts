import { expect, test } from "bun:test";

import { recordStep } from "../task-drawing/transitions-hiding-off";

const state = {
  selection: { anchor: 1, head: 1, type: "text" },
  shown: [true],
  tree: { type: "doc" },
};

test("the transition capture refuses a step key recorded twice", () => {
  recordStep("task-form-checked-heading/typing-before/1:typing-before: start", state);
  recordStep("task-form-checked-heading/typing-after/1:typing-after: start", state);
  expect(() =>
    recordStep("task-form-checked-heading/typing-before/1:typing-before: start", state)
  ).toThrow("recorded task-form-checked-heading/typing-before/1:typing-before: start twice");
});
