import { expect, test } from "bun:test";
import { type EffectInput, effectInputSchema } from "./contract";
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
  baseline: { total: 20, failed: 0, samples: twenty(16, 25) },
  comparison: { total: 20, failed: 0, samples: twenty(12, 25) },
  destination: {
    state: "observed",
    revision: input.revision,
    at: "2026-01-20T06:00:00Z",
    detail: "Observed in the selected workflow.",
    href: null,
  },
  changes: [],
  containment: null,
  criteriaRecord: { verified: true, detail: "Pull request #100 names the criteria." },
  coverage: [],
};

test("passes at 75% of baseline with exactly 20 observations and unchanged tail", () => {
  const result = compare(input, matching);
  expect(result.verdict).toBe("met");
  expect(result.baseline).toEqual({
    total: 20,
    measured: 20,
    failed: 0,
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
  const result = compare(input, { ...matching, comparison: { total: 20, failed: 0, samples } });
  expect(result.comparison.median).toBe(600_000);
  expect(result.comparison.p90).toBe(1_080_000);
});

test("absolute median limit can pass even when the relative limit fails", () => {
  const result = compare(input, {
    ...matching,
    baseline: { total: 20, failed: 0, samples: twenty(11, 25) },
    comparison: { total: 20, failed: 0, samples: twenty(10, 25) },
  });
  expect(result.verdict).toBe("met");
});

test("a worse 90th percentile fails even when the median is much better", () => {
  const result = compare(input, {
    ...matching,
    comparison: { total: 20, failed: 0, samples: twenty(4, 26) },
  });
  expect(result.verdict).toBe("not-met");
  expect(result.comparison.p90).toBe(1_560_000);
});

test("an absolute 90th percentile limit fails a tail above it", () => {
  const withLimit = { ...input, criteria: { ...input.criteria, p90Minutes: 24 } };
  const result = compare(withLimit, matching);
  expect(result.verdict).toBe("not-met");
  expect(result.reasons).toEqual([
    "The comparison 90th percentile exceeds the stated duration limit.",
  ]);
  expect(
    compare({ ...withLimit, criteria: { ...withLimit.criteria, p90Minutes: 25 } }, matching).verdict
  ).toBe("met");
});

test("an unselected tail criterion does not change the median verdict", () => {
  const onlyMedian = { ...input, criteria: { ...input.criteria, p90Percent: undefined } };
  const result = compare(onlyMedian, {
    ...matching,
    comparison: { total: 20, failed: 0, samples: twenty(4, 26) },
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
    { total: null, failed: 0, samples: matching.comparison.samples },
    { total: 0, failed: 0, samples: [] },
    { total: 23, failed: 0, samples: matching.comparison.samples },
    { total: 19, failed: 0, samples: matching.comparison.samples.slice(0, 19) },
  ]) {
    expect(compare(input, { ...matching, comparison }).verdict).toBe("not-verifiable");
  }
  const result = compare(input, {
    ...matching,
    comparison: { total: null, failed: null, samples: [] },
  });
  expect(result.comparison.median).toBeNull();
});

test("failed attempts are neither measured nor missing, but a higher failure share blocks a pass", () => {
  const fewerFailures = {
    ...matching,
    baseline: { total: 30, failed: 10, samples: twenty(16, 25) },
    comparison: { total: 22, failed: 2, samples: twenty(12, 25) },
  };
  const passing = compare(input, fewerFailures);
  expect(passing.verdict).toBe("met");
  expect(passing.comparison.failed).toBe(2);
  const moreFailures = compare(input, {
    ...fewerFailures,
    comparison: { total: 40, failed: 20, samples: twenty(12, 25) },
  });
  expect(moreFailures.verdict).toBe("not-verifiable");
  expect(moreFailures.reasons).toEqual([
    "A larger share of attempts failed in the comparison (20 of 40) than in the baseline (10 of 30), so the two windows measure different populations.",
  ]);
});

test("the historical comparison window ends before the earliest selected merge", () => {
  const result = compare(historicalCase, matching);
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toContain("The comparison starts before the change.");
});

test("a baseline that runs past the change is not a before window", () => {
  const late = { ...input, baseline: { from: "2026-01-14T00:00:00Z", to: "2026-01-21T00:00:00Z" } };
  const result = compare(late, matching);
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toEqual(["The baseline ends after the change."]);
});

test("a comparison before the destination saw the change is not a post-change window", () => {
  const destination = { ...matching.destination, at: "2026-01-22T00:00:00Z" };
  expect(compare(input, { ...matching, destination }).verdict).toBe("not-verifiable");
});

test("a destination receipt after the cutoff does not count", () => {
  const destination = { ...matching.destination, at: "2026-01-28T07:00:00Z" };
  const result = compare(input, { ...matching, destination });
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toContain("The destination observation is after the cutoff.");
});

test("a change time that is not the pull request's recorded merge time cannot pass", () => {
  const recorded = {
    number: input.number ?? 0,
    state: "merged" as const,
    at: "2026-01-20T05:41:44.000Z",
    revision: input.revision,
    href: "https://github.com/example/tools/pull/100",
  };
  expect(compare(input, { ...matching, changes: [recorded] }).verdict).toBe("met");
  const result = compare(input, {
    ...matching,
    changes: [{ ...recorded, at: "2026-01-20T05:00:00.000Z" }],
  });
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toEqual([
    "The change time is not the recorded merge time of pull request #100 (2026-01-20T05:00:00.000Z).",
  ]);
});

test("99 failures and 1 success per window cannot pass at the default rules", () => {
  const { minSamples: _chosen, ...defaults } = input.criteria;
  const atDefaults = effectInputSchema.parse({ ...input, criteria: defaults });
  expect(atDefaults.criteria.minSamples).toBe(20);
  expect(
    effectInputSchema.safeParse({ ...input, criteria: { ...input.criteria, minSamples: 1 } })
      .success
  ).toBe(false);
  const result = compare(atDefaults, {
    ...matching,
    baseline: { total: 100, failed: 99, samples: [16 * minute] },
    comparison: { total: 100, failed: 99, samples: [12 * minute] },
  });
  expect(result.verdict).toBe("not-verifiable");
  expect(result.reasons).toEqual([
    "The baseline has 1 measured results. It needs at least 20.",
    "More than 50% of the baseline's attempts failed (99 of 100), so its successful runs are not a representative sample.",
    "The comparison has 1 measured results. It needs at least 20.",
    "More than 50% of the comparison's attempts failed (99 of 100), so its successful runs are not a representative sample.",
  ]);
  const halfFailed = compare(input, {
    ...matching,
    baseline: { total: 40, failed: 20, samples: twenty(16, 25) },
    comparison: { total: 40, failed: 20, samples: twenty(12, 25) },
  });
  expect(halfFailed.verdict).toBe("met");
});

test("a comparison with too many attempts not known to contain the change cannot pass", () => {
  const passing = compare(input, {
    ...matching,
    containment: { contains: 20, lacks: 5, unchecked: 1 },
  });
  expect(passing.verdict).toBe("met");
  expect(passing.containment).toEqual({ contains: 20, lacks: 5, unchecked: 1 });
  const without = compare(input, {
    ...matching,
    containment: { contains: 20, lacks: 7, unchecked: 0 },
  });
  expect(without.verdict).toBe("not-verifiable");
  expect(without.reasons).toEqual([
    "7 of 27 comparison attempts ran a revision without the change. Over 25% of attempts are not known to contain the change, so the comparison does not measure it.",
  ]);
  const pending = compare(input, {
    ...matching,
    containment: { contains: 20, lacks: 0, unchecked: 10 },
  });
  expect(pending.reasons[0]).toBe(
    "0 of 30 comparison attempts ran a revision without the change and 10 are not yet checked against GitHub; run the comparison again in a few minutes to finish the check. Over 25% of attempts are not known to contain the change, so the comparison does not measure it."
  );
});
