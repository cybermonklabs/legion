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

test("comparison input needs a cutoff at or after the change and the comparison end", () => {
  const later = { from: "2026-01-21T00:00:00Z", to: "2026-01-28T00:00:00Z" };
  const valid = { ...historicalCase, comparison: later, cutoff: "2026-01-28T00:00:00Z" };
  expect(effectInputSchema.safeParse(valid).success).toBe(true);
  for (const cutoff of ["2026-01-27T23:59:59Z", "2026-01-20T05:00:00Z"]) {
    const result = effectInputSchema.safeParse({ ...valid, cutoff });
    expect(result.success).toBe(false);
    expect(result.error?.issues.map(({ path }) => path.join("."))).toEqual(["cutoff"]);
  }
});

test("comparison input rejects a wrong repository and an absent workflow identity", () => {
  expect(
    effectInputSchema.safeParse({ ...historicalCase, repository: "not-a-repository" }).success
  ).toBe(false);
  expect(
    effectInputSchema.safeParse({
      ...historicalCase,
      metric: "workflow-duration",
      workflowEvent: "push",
      workflow: undefined,
      destinationWorkflow: ".github/workflows/main.yaml",
    }).success
  ).toBe(false);
});

test("a branch destination needs a push workflow, which may differ from the measured one", () => {
  const { workflow: _measured, ...waitCase } = historicalCase;
  const missing = effectInputSchema.safeParse(waitCase);
  expect(missing.error?.issues.map(({ path }) => path.join("."))).toEqual(["destinationWorkflow"]);
  expect(
    effectInputSchema.safeParse({ ...waitCase, destinationWorkflow: ".github/workflows/main.yaml" })
      .success
  ).toBe(true);
  expect(effectInputSchema.safeParse({ ...waitCase, destination: "production" }).success).toBe(
    true
  );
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
