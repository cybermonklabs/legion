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
  const records = [
    ...sample("a", [...Array(19).fill(2), 8]),
    ...sample("b", Array(20).fill(2)),
    ...sample("c", Array(20).fill(2)),
  ];
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.false_alarm).toEqual({ events: 1, total: 20 });
  expect(cell?.detection).toEqual({ events: 60, total: 60 });
  // Every experiment's own limit is 2, so the bound has no spread to widen it.
  expect(cell?.multiplier).toBe(2);
  expect(cell?.reason).toBeNull();
});

test("a failed held-out fold cannot hide in the pooled rate or contribute to its own fit", () => {
  const records = [
    ...sample("a", [...Array(18).fill(2), 8, 8]),
    ...sample("b", Array(40).fill(2)),
    ...sample("c", Array(40).fill(2)),
  ];
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.false_alarm).toEqual({ events: 2, total: 20 });
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.multiplier).toBe(2);
  expect(cell?.multiplier).toBeNull();
  expect(cell?.reason).toBe("A held-out experiment exceeded the 5% false-alarm limit.");
});

test("a held-out experiment with fewer than 20 judged pairs counts neither as a pass nor as a fail", () => {
  // d's 19 pairs are all false alarms, but one false alarm in 19 is already over 5%. The doubled
  // values stand far above every bound.
  const quiet = ["a", "b", "c"].flatMap((e) => sample(e, Array(20).fill(2), 1000));
  const [cell] = calibration.fitCalibration([...quiet, ...sample("d", Array(19).fill(9), 1000)]);
  const d = cell?.folds.find((fold) => fold.experiment === "d");
  expect([d?.counted, d?.false_alarm]).toEqual([false, { events: 19, total: 19 }]);
  expect(cell?.false_alarm).toEqual({ events: 0, total: 20 });
  expect(cell?.detection).toEqual({ events: 60, total: 60 });
  expect(cell?.reason).toBeNull();
  // The record names d, so a qualifying cell does not hide the experiment it could not judge.
  expect(cell?.unjudged_experiments).toEqual([{ experiment: "d", judged_pairs: 19 }]);
  // With two experiments of 20 judged pairs, neither has two others to fit its multiplier from, so
  // no fold counts: c and d have a multiplier from a and b, but too few pairs to be judged.
  const [short] = calibration.fitCalibration([
    ...quiet.filter((pair) => pair.experiment !== "c"),
    ...sample("c", Array(19).fill(2)),
    ...sample("d", Array(19).fill(2)),
  ]);
  expect(short?.folds.map((fold) => fold.counted)).toEqual([false, false, false, false]);
  expect(short?.folds.map((fold) => fold.multiplier)).toEqual([null, null, 2, 2]);
  expect(short?.false_alarm).toBeNull();
  expect(short?.unjudged_experiments).toEqual([
    { experiment: "a", judged_pairs: 20 },
    { experiment: "b", judged_pairs: 20 },
    { experiment: "c", judged_pairs: 19 },
    { experiment: "d", judged_pairs: 19 },
  ]);
  expect(short?.multiplier).toBeNull();
  expect(short?.reason).toBe(
    "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each."
  );
});

test("an experiment with fewer than 20 judged pairs enters no fit", () => {
  // Own limits 0.98, 1, 1.05 and 0.95 bound a fifth experiment at about 1.11. One more experiment
  // of a single pair at 1e-4 would widen that bound to about 2,361; it has no measured own limit,
  // so it enters neither a fold's fit nor the record's.
  const steady = [0.98, 1, 1.05, 0.95];
  const records = [
    ...steady.flatMap((limit, i) => sample("abcd"[i] as string, Array(20).fill(limit))),
    ...sample("e", [1e-4]),
  ];
  expect(calibration.boundMultiplier([...steady, 1e-4])).toBeGreaterThan(2000);
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.multiplier).toBeCloseTo(
    calibration.boundMultiplier([1, 1.05, 0.95]) as number,
    12
  );
  expect(cell?.reason).toBeNull();
  expect(cell?.multiplier).toBeCloseTo(calibration.boundMultiplier(steady) as number, 12);
  expect(cell?.multiplier).toBeLessThan(1.2);
  expect(cell?.unjudged_experiments).toEqual([{ experiment: "e", judged_pairs: 1 }]);
});

test("too few judged doubled values block a verdict", () => {
  // Three experiments of 20 unchanged pairs each pass the false-alarm bar, and no doubled value is
  // judged.
  const records = ["a", "b", "c"].flatMap((e) => sample(e, Array(20).fill(2), null));
  const [cell] = calibration.fitCalibration(records);
  expect([cell?.false_alarm, cell?.detection]).toEqual([{ events: 0, total: 20 }, null]);
  expect(cell?.multiplier).toBeNull();
  expect(cell?.reason).toBe(
    "Too few doubled values could be judged across the held-out experiments."
  );
  expect(cell?.unjudged_experiments).toEqual([]);
});

test("each training multiplier excludes every pair of the held-out experiment", () => {
  const [cell] = calibration.fitCalibration([
    ...sample("a", Array(20).fill(9)),
    ...sample("b", Array(20).fill(2)),
    ...sample("c", Array(20).fill(2)),
  ]);
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.multiplier).toBe(2);
  expect(cell?.folds.find((fold) => fold.experiment === "a")?.false_alarm).toEqual({
    events: 20,
    total: 20,
  });
});

test("an unmeasured fold or fewer than half the doubled values blocks a verdict", () => {
  const records = ["a", "b", "c"].flatMap((e) => sample(e, Array(20).fill(2), 2));
  const [weak] = calibration.fitCalibration(records);
  expect(weak?.detection).toEqual({ events: 0, total: 60 });
  expect(weak?.multiplier).toBeNull();
  expect(weak?.reason).toBe(
    "The held-out calibration detected fewer than half of the doubled values."
  );
  // c has no judged pair: its fold does not count, and the three others still do.
  const [missing] = calibration.fitCalibration([
    ...sample("a", Array(20).fill(2)),
    ...sample("b", Array(20).fill(2)),
    ...sample("c", [null], null),
    ...sample("d", Array(20).fill(2)),
  ]);
  expect(missing?.folds.find((fold) => fold.experiment === "c")?.false_alarm).toBeNull();
  expect(missing?.folds.map((fold) => fold.counted)).toEqual([true, true, false, true]);
  expect(missing?.unjudged_experiments).toEqual([{ experiment: "c", judged_pairs: 0 }]);
  expect(missing?.detection).toEqual({ events: 60, total: 60 });
  expect(missing?.detection_all_pairs).toEqual({ events: 60, total: 61 });
  expect(missing?.multiplier).toBe(2);
  const [unmeasured] = calibration.fitCalibration([
    ...sample("a", Array(20).fill(2)),
    ...sample("b", Array(20).fill(2)),
    ...sample("c", [null], null),
  ]);
  expect(unmeasured?.multiplier).toBeNull();
  expect(unmeasured?.reason).toBe(
    "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each."
  );
});

test("detection of exactly half the doubled values is enough", () => {
  // Own limits of 2 give a multiplier of 2; half of the doubled values are above it.
  const records = ["a", "b", "c"].flatMap((e) =>
    sample(e, Array(20).fill(2)).map((pair, i) => ({ ...pair, doubled: i % 2 === 0 ? 3 : 1 }))
  );
  const [cell] = calibration.fitCalibration(records);
  expect(cell?.detection).toEqual({ events: 30, total: 60 });
  expect([cell?.multiplier, cell?.reason]).toEqual([2, null]);
});

test("two experiments cannot bound a third", () => {
  const [cell] = calibration.fitCalibration(
    ["a", "b"].flatMap((e) => sample(e, Array(20).fill(2)))
  );
  expect(cell?.folds.map((fold) => fold.multiplier)).toEqual([null, null]);
  expect(cell?.multiplier).toBeNull();
  expect(cell?.reason).toBe(
    "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each."
  );
});

test("own limits under 1 enter the bound as they are, and the multiplier is at least 1", () => {
  // Own limits 0.5, 1 and 2: on a log scale a mean of 0 and a standard deviation of ln 2. A floor
  // of 1 before the log would make them 0, 0 and ln 2 and narrow the bound.
  const spread = [
    ...sample("a", Array(20).fill(0.5)),
    ...sample("b", Array(20).fill(1)),
    ...sample("c", Array(20).fill(2)),
  ].map((pair) => ({ ...pair, doubled: 1000 }));
  const [wide] = calibration.fitCalibration(spread);
  expect(wide?.multiplier).toBeCloseTo(2 ** (2.92 * Math.sqrt(4 / 3)), 9);
  // Own limits all 0.5 give a bound of 0.5, raised to 1: a difference under one spread is never
  // real.
  const [low] = calibration.fitCalibration(
    ["a", "b", "c"].flatMap((e) => sample(e, Array(20).fill(0.5), 1000))
  );
  expect(low?.folds.map((fold) => fold.multiplier)).toEqual([1, 1, 1]);
  expect([low?.multiplier, low?.reason]).toEqual([1, null]);
  expect(calibration.boundMultiplier([0.5, 0.5, 0.5])).toBe(1);
  expect(calibration.boundMultiplier([0, 1, 1])).toBeGreaterThan(1e6);
  expect(calibration.boundMultiplier([2])).toBeNull();
});

test("equal own limits give that limit as the multiplier at any scale, so a score equal to it is no false alarm", () => {
  // exp(log x) rounds to just below x for 5 (4.999999999999999) and 1000 (999.9999999999998); without
  // the snap to an equal own limit, every held-out score of x would be a false alarm.
  for (const x of [5, 1000, 4000]) {
    expect(calibration.boundMultiplier([x, x, x])).toBe(x);
    const [cell] = calibration.fitCalibration(
      ["a", "b", "c"].flatMap((e) => sample(e, Array(20).fill(x), 3 * x))
    );
    expect(cell?.false_alarm).toEqual({ events: 0, total: 20 });
    expect([cell?.multiplier, cell?.reason]).toEqual([x, null]);
  }
  // Distinct own limits keep their bound: the snap applies only within a relative 1e-12.
  expect(calibration.boundMultiplier([0.5, 1, 2])).toBeCloseTo(2 ** (2.92 * Math.sqrt(4 / 3)), 9);
});

test("the prediction bound snaps only to own limits within the rounding tolerance", () => {
  const limits = Array(19).fill(2);
  const withinTolerance = 2 + 2e-12;
  const outsideTolerance = 2 + 1e-11;
  expect(calibration.boundMultiplier([...limits, withinTolerance])).toBe(withinTolerance);
  expect(calibration.boundMultiplier([...limits, outsideTolerance])).toBeLessThan(outsideTolerance);
});

test("the multiplier is the 95% prediction bound of the experiments' own limits", () => {
  // Own limits 2, 4 and 8: on a log scale a mean of ln 4 and a standard deviation of ln 2.
  const records = [
    ...sample("a", Array(20).fill(2)),
    ...sample("b", Array(20).fill(4)),
    ...sample("c", Array(20).fill(8)),
  ].map((pair) => ({ ...pair, doubled: 1000 }));
  const [cell] = calibration.fitCalibration(records);
  expect(calibration.t95(2)).toBe(2.92);
  expect(cell?.multiplier).toBeCloseTo(4 * 2 ** (2.92 * Math.sqrt(4 / 3)), 9);
  // Held out, c's own limit of 8 is within the bound of 2 and 4: 2 * sqrt(2) * 2 ** (6.3138 * ...).
  const c = cell?.folds.find((fold) => fold.experiment === "c");
  expect(c?.multiplier).toBeCloseTo(
    Math.SQRT2 * 2 * 2 ** (6.3138 * Math.SQRT1_2 * Math.sqrt(3 / 2)),
    9
  );
  expect(c?.false_alarm).toEqual({ events: 0, total: 20 });
});

test("Student t over 30 degrees of freedom follows the series", () => {
  expect(calibration.t95(30)).toBe(1.6973);
  expect(calibration.t95(31)).toBeCloseTo(1.6955, 4);
  expect(calibration.t95(120)).toBeCloseTo(1.6577, 4);
  expect(calibration.t95(100_000)).toBeCloseTo(1.6449, 4);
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
