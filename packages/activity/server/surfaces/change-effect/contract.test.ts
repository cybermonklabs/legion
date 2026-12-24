import { expect, test } from "bun:test";
import { effectInputSchema } from "./contract";
import { beforeChangeCase as historicalCase } from "./test-case";

test("comparison input rejects a missing criterion and overlapping or reversed windows", () => {
  expect(effectInputSchema.safeParse(historicalCase).success).toBe(true);
  expect(
    effectInputSchema.safeParse({
      ...historicalCase,
      criteria: {
        ...historicalCase.criteria,
        medianPercent: null,
        medianMinutes: null,
        p90Percent: null,
      },
    }).success
  ).toBe(false);
  expect(
    effectInputSchema.safeParse({ ...historicalCase, baseline: historicalCase.comparison }).success
  ).toBe(false);
  expect(
    effectInputSchema.safeParse({
      ...historicalCase,
      comparison: { from: historicalCase.comparison.to, to: historicalCase.comparison.from },
    }).success
  ).toBe(false);
});

test("comparison input rejects a future evidence window, wrong repository, and absent workflow identity", () => {
  expect(
    effectInputSchema.safeParse({ ...historicalCase, cutoff: historicalCase.comparison.from })
      .success
  ).toBe(false);
  expect(
    effectInputSchema.safeParse({ ...historicalCase, repository: "not-a-repository" }).success
  ).toBe(false);
  expect(
    effectInputSchema.safeParse({
      ...historicalCase,
      metric: "workflow-duration",
      workflow: undefined,
    }).success
  ).toBe(false);
});

test("change-record criteria need a source link, but reader-set criteria do not", () => {
  const criteria = { ...historicalCase.criteria, source: null };
  expect(effectInputSchema.safeParse({ ...historicalCase, criteria }).success).toBe(false);
  expect(
    effectInputSchema.safeParse({
      ...historicalCase,
      criteria: { ...criteria, sourceKind: "reader" },
    }).success
  ).toBe(true);
});
