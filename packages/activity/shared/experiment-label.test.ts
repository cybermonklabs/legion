import { expect, test } from "bun:test";
import { experimentId, labelExperimentId } from "./experiment-label";

// The table of the API design's section "The experiment routes: the agreed contract", every row
// with its answer.
test.each([
  ["experiment:exp-a", "exp-a"],
  ["experiment:exp--a", "exp--a"],
  ["experiment:", null],
  ["experiment:exp_a", null],
  ["experiment:EXP-a-02", null],
  ["experiment:9lives", null],
  ["experiment:a", null],
  [`experiment:${"a".repeat(31)}`, null],
  ["exp-a", null],
])("the label %p names the experiment ID %p", (label, id) => {
  expect(labelExperimentId(label)).toBe(id);
});

test("an ID of 30 characters is the longest the rule takes, and an ID may end with a dash", () => {
  expect(labelExperimentId(`experiment:${"a".repeat(30)}`)).toBe("a".repeat(30));
  expect(labelExperimentId("experiment:exp-a-")).toBe("exp-a-");
});

test.each([
  ["exp-b", "exp-b"],
  ["exp--a", "exp--a"],
  ["experiment:exp-b", null],
  ["EXP-b-01", null],
  ["exp_a", null],
  ["9lives", null],
  ["a", null],
  ["a".repeat(31), null],
])("the top-level route's ID %p is the experiment ID %p", (value, id) => {
  expect(experimentId(value)).toBe(id);
});
