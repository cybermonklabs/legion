import { expect, test } from "bun:test";
import type { EffectInput } from "./contract";
import { compare, type EffectEvidence } from "./method";
import { beforeChangeCase as historicalCase } from "./test-case";

const input: EffectInput = {
  ...historicalCase,
  comparison: { from: "2026-01-21T00:00:00Z", to: "2026-01-28T00:00:00Z" },
  cutoff: "2026-01-28T06:00:00Z",
};
const minute = 60_000;
const twenty = (middle: number, tail: number) =>
  Array.from({ length: 20 }, (_, i) => (i < 17 ? middle : tail) * minute);
const matching: EffectEvidence = {
  baseline: { total: 20, samples: twenty(16, 25) },
  comparison: { total: 20, samples: twenty(12, 25) },
  destination: {
    state: "observed",
    revision: input.revision,
    at: "2026-01-20T06:00:00Z",
    detail: "Observed in the selected workflow.",
    href: null,
  },
  changes: [],
  coverage: [],
};

test("passes at 75% of baseline with exactly 20 observations and unchanged tail", () => {
  const result = compare(input, matching);
  expect(result.verdict).toBe("met");
  expect(result.baseline).toEqual({
    total: 20,
    measured: 20,
    min: 960_000,
    p25: 960_000,
    median: 960_000,
    p75: 960_000,
    p90: 1_500_000,
    max: 1_500_000,
  });
  expect(result.comparison.median).toBe(720_000);
});

test("the approved replay uses nearest-rank quantiles, not interpolation", () => {
  const samples = Array.from({ length: 20 }, (_, index) => (index + 1) * minute);
  const result = compare(input, { ...matching, comparison: { total: 20, samples } });
  expect(result.comparison.median).toBe(600_000);
  expect(result.comparison.p90).toBe(1_080_000);
});

test("absolute median limit can pass even when the relative limit fails", () => {
  const result = compare(input, {
    ...matching,
    baseline: { total: 20, samples: twenty(11, 25) },
    comparison: { total: 20, samples: twenty(10, 25) },
  });
  expect(result.verdict).toBe("met");
});

test("a worse 90th percentile fails even when the median is much better", () => {
  const result = compare(input, { ...matching, comparison: { total: 20, samples: twenty(4, 26) } });
  expect(result.verdict).toBe("not-met");
  expect(result.comparison.p90).toBe(1_560_000);
});

test("an unselected tail criterion does not change the median verdict", () => {
  const onlyMedian = { ...input, criteria: { ...input.criteria, p90Percent: undefined } };
  const result = compare(onlyMedian, {
    ...matching,
    comparison: { total: 20, samples: twenty(4, 26) },
  });
  expect(result.verdict).toBe("met");
});

test("destination evidence for the wrong revision fails despite passing numbers", () => {
  const destination = { ...matching.destination, revision: "b".repeat(40) };
  expect(compare(input, { ...matching, destination }).verdict).toBe("not-met");
});

test("a merge and even passing numbers do not verify deployment at the intended destination", () => {
  const destination = {
    ...matching.destination,
    state: "unknown" as const,
    at: null,
    revision: null,
  };
  expect(compare(input, { ...matching, destination }).verdict).toBe("not-verifiable");
});

test("unknown denominator, no observations, or excessive missing data cannot pass", () => {
  for (const comparison of [
    { total: null, samples: matching.comparison.samples },
    { total: 0, samples: [] },
    { total: 23, samples: matching.comparison.samples },
    { total: 19, samples: matching.comparison.samples.slice(0, 19) },
  ]) {
    expect(compare(input, { ...matching, comparison }).verdict).toBe("not-verifiable");
  }
  const result = compare(input, { ...matching, comparison: { total: null, samples: [] } });
  expect(result.comparison.median).toBeNull();
});

test("the historical comparison window ends before the earliest selected merge", () => {
  const result = compare(historicalCase, matching);
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toContain("The comparison starts before the change.");
});

test("a comparison before the destination saw the change is not a post-change window", () => {
  const destination = { ...matching.destination, at: "2026-01-22T00:00:00Z" };
  expect(compare(input, { ...matching, destination }).verdict).toBe("not-verifiable");
});
