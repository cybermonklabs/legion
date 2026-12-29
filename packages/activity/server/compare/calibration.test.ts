import { expect, test } from "bun:test";
import * as calibration from "./calibration";
import * as issues from "./issues";

const score = (experiment: string, unchanged: number | null, doubled: number | null) => ({
  experiment,
  measure: "part_share:work",
  form: "before_after" as const,
  baseline: [0, 14_400_000] as const,
  compared: [14_400_000, 28_800_000] as const,
  unchanged,
  doubled,
  unchanged_reason: unchanged === null ? "Missing inputs." : null,
  doubled_reason: doubled === null ? "Missing inputs." : null,
});

function sample(experiment: string, values: (number | null)[], doubled: number | null = 10) {
  return values.map((value, i) => {
    const start = i * 28_800_000;
    return {
      ...score(experiment, value, doubled),
      baseline: [start, start + 14_400_000] as const,
      compared: [start + 14_400_000, start + 28_800_000] as const,
    };
  });
}

test("a fold at exactly one false alarm in twenty qualifies and ties do not count", () => {
  const records = [...sample("a", [...Array(19).fill(2), 8]), ...sample("b", Array(20).fill(2))];
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.false_alarm).toEqual({ events: 1, total: 20 });
  expect(cell?.detection).toEqual({ events: 40, total: 40 });
  expect(cell?.multiplier).toBe(2);
  expect(cell?.reason).toBeNull();
});

test("a failed held-out fold cannot hide in the pooled rate or contribute to its own fit", () => {
  const records = [...sample("a", [2, 8, 8]), ...sample("b", Array(40).fill(2))];
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.false_alarm).toEqual({ events: 2, total: 3 });
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.multiplier).toBe(2);
  expect(cell?.multiplier).toBeNull();
});

test("each training multiplier excludes every pair of the held-out experiment", () => {
  const [cell] = calibration.fitCalibration([
    ...sample("a", [7, 8, 9]),
    ...sample("b", Array(20).fill(2)),
  ]);
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.multiplier).toBe(2);
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.false_alarm).toEqual({
    events: 3,
    total: 3,
  });
});

test("an unmeasured fold or fewer than half the doubled shares blocks a verdict", () => {
  const records = [...sample("a", Array(20).fill(2), 2), ...sample("b", Array(20).fill(2), 2)];
  const [weak] = calibration.fitCalibration(records);
  expect(weak?.detection).toEqual({ events: 0, total: 40 });
  expect(weak?.multiplier).toBeNull();
  const [missing] = calibration.fitCalibration([
    ...sample("a", Array(20).fill(2)),
    ...sample("b", Array(20).fill(2)),
    ...sample("c", [null], null),
  ]);
  expect(missing?.folds.find((fold) => fold.experiment === "c")?.false_alarm).toBeNull();
  expect(missing?.detection).toEqual({ events: 40, total: 40 });
  expect(missing?.detection_all_pairs).toEqual({ events: 40, total: 41 });
  expect(missing?.multiplier).toBeNull();
});

test("within-window splits do not enter the observed-period fit", () => {
  expect(() =>
    calibration.fitCalibration([
      { ...score("a", 2, 4), form: "two_selections", compared: [0, 14_400_000] },
    ])
  ).toThrow(/nonoverlapping/);
});

test("an empty scan cannot produce a passing calibration", () => {
  expect(() => calibration.fitCalibration([])).toThrow(/No observed period pairs/);
});

test("two distinct issues in each arm give the issue-clustered threshold", () => {
  const armA = [
    { numerator: 1, denominator: 2 },
    { numerator: 3, denominator: 6 },
  ];
  const armB = [
    { numerator: 1, denominator: 4 },
    { numerator: 3, denominator: 4 },
  ];
  const result = issues.issueComparison(armA, armB);
  expect(result).toHaveProperty("difference", 0);
  expect(result).toHaveProperty("baseThreshold");
  if (!("baseThreshold" in result)) throw new Error("Missing threshold");
  expect(result.baseThreshold).toBeCloseTo(1.075663, 6);
  expect(issues.issueComparison(armA, armA)).toHaveProperty("reason");
});
