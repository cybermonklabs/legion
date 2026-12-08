import { expect, test } from "bun:test";
import {
  DISPATCH_TASK_SIZE_VALUES,
  PLAN_TASK_SIZE_MAX_MINUTES,
  planTaskSizeProblem,
} from "./dispatch-task-size";

test.each([...DISPATCH_TASK_SIZE_VALUES])("decides authored task size %p", ({ value, ok }) => {
  expect(planTaskSizeProblem(value) === undefined).toBe(ok);
});

test("size bounds the total, not the positivity or spelling of each component", () => {
  expect(planTaskSizeProblem(`0h${PLAN_TASK_SIZE_MAX_MINUTES}m`)).toBeUndefined();
  expect(planTaskSizeProblem(`${PLAN_TASK_SIZE_MAX_MINUTES + 1}m`)).toBeDefined();
  expect(planTaskSizeProblem(`${"0".repeat(1024)}1h000m`)).toBeUndefined();
  for (const value of [null, undefined, true, 45, ["45m"], {}]) {
    expect(planTaskSizeProblem(value)).toBeDefined();
  }
});
