import { expect, test } from "bun:test";

import { COMPARE, evalItem, evalSeries, WINDOW } from "../../__tests__/evals-fixture";
import type { EvalListItem } from "../../api/types";
import {
  type ChartModel,
  dayChartModel,
  type EvalRange,
  everyEvalModel,
  highestOf,
  lowestOf,
} from "./chart-model";

// A chart's series read without its days (`chartSeries`'s `days` off), as a section's box draws
// it before the section's code has loaded (dispatch://INFRA-2918): everything a chart
// holding its marks back draws reads as it does with them.

const SPEC = {
  headline: ["median", "n"],
  label: "Minutes",
  statistics: [
    { id: "median", label: "Median" },
    { id: "p90", label: "p90" },
    { id: "n", label: "Runs" },
  ],
};

/** An eval whose `minutes` series holds a day of the window and a compare range of `compareDays`
 *  (null: none answered), with its window and compare figures and their change. */
function timed(compareDays: { day: string; statistics: Record<string, number | null> }[] | null) {
  return evalItem("pr-ci", "ci", [
    evalSeries("minutes", "minutes", {
      change: { median: 2, n: 1, p90: null },
      compare: { median: 10, n: 3, p90: null },
      compare_days: compareDays,
      days: [{ day: "2026-11-02", statistics: { median: 12, n: 4, p90: 30 } }],
      is_primary: true,
      via_repository: 2,
      window: { median: 12, n: 4, p90: 30 },
    }),
  ]);
}

/** Whether `model`'s compare range holds no value at any day, as `EvalChart` reads it. */
function compareEmpty(model: ChartModel): boolean {
  return model.series.every(
    (series) =>
      series.compareEmpty ??
      series.points.every((point) =>
        Object.values(point.compare ?? {}).every((value) => value.value === null)
      )
  );
}

const CASES: [string, EvalListItem, EvalRange | null][] = [
  [
    "a compare range holding a value",
    timed([{ day: "2026-10-30", statistics: { median: 10, n: 3, p90: null } }]),
    COMPARE,
  ],
  [
    "a compare range of no value",
    timed([{ day: "2026-10-30", statistics: { median: null, n: null, p90: null } }]),
    COMPARE,
  ],
  ["a compare range of no day", timed([]), COMPARE],
  ["a compare range the read answered no days of", timed(null), COMPARE],
  [
    "a compare day past the window's length",
    timed([{ day: "2026-11-01", statistics: { median: 10, n: 3, p90: 1 } }]),
    { ...COMPARE, days: 4, to: "2026-11-02T00:00:00Z" },
  ],
  [
    "no compare range",
    timed([{ day: "2026-10-30", statistics: { median: 10, n: 3, p90: 1 } }]),
    null,
  ],
];

test.each(CASES)(
  "a series read without its days draws what it draws with them, but its days: %s",
  (_name, item, compare) => {
    const ranges = { compare, window: WINDOW };
    const now = Date.parse("2026-11-20T00:00:00Z");
    const head = { kind: "timing", name: "pr-ci", title: "PR CI" };
    const withDays = dayChartModel(ranges, item, head, [{ name: "minutes", spec: SPEC }], now);
    const without = dayChartModel(
      ranges,
      item,
      head,
      [{ name: "minutes", spec: SPEC }],
      now,
      false
    );
    if (withDays === null || without === null) throw new Error("the eval holds its series");
    expect(withDays.series[0]?.points).toHaveLength(3);
    expect(without.series[0]?.points).toEqual([]);
    expect(without.series[0]?.compareEmpty).toBe(compareEmpty(withDays));
    expect(withDays.series[0]?.compareEmpty).toBeUndefined();
    // Everything else, its window's figures and changes and its notes among them, alike.
    const rest = (model: ChartModel) =>
      model.series.map(({ compareEmpty: _empty, points: _points, ...series }) => series);
    expect(rest(without)).toEqual(rest(withDays));
    expect({ ...without, series: [] }).toEqual({ ...withDays, series: [] });
  }
);

test("an eval no section draws by name reads its series without their days as with them", () => {
  const item = timed([{ day: "2026-10-30", statistics: { median: 10, n: 3, p90: null } }]);
  const ranges = { compare: COMPARE, window: WINDOW };
  const now = Date.parse("2026-11-20T00:00:00Z");
  const withDays = everyEvalModel(ranges, item, now);
  const without = everyEvalModel(ranges, item, now, false);
  expect(without?.series.map((series) => series.points)).toEqual([[]]);
  expect(without?.series.map((series) => series.headline)).toEqual(
    withDays?.series.map((series) => series.headline)
  );
  expect(without?.series.map((series) => series.window)).toEqual(
    withDays?.series.map((series) => series.window)
  );
});

// `lowestOf` and `highestOf` answer what `Math.min(...values)` and `Math.max(...values)` answer,
// a value at a time: each case names that answer, and the spread is asserted to give it too.
const EXTENT_CASES: [string, number[], number, number][] = [
  ["no value", [], Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY],
  ["one value", [3], 3, 3],
  ["values out of order", [2, -5, 9, 0.5], -5, 9],
  ["NaN first", [Number.NaN, 1, 2], Number.NaN, Number.NaN],
  ["NaN between", [1, Number.NaN, 2], Number.NaN, Number.NaN],
  ["NaN last", [1, 2, Number.NaN], Number.NaN, Number.NaN],
  ["NaN beside -0 and 0", [0, Number.NaN, -0], Number.NaN, Number.NaN],
  ["0 then -0", [0, -0], -0, 0],
  ["-0 then 0", [-0, 0], -0, 0],
  ["-0 alone", [-0], -0, -0],
  ["Infinity among values", [4, Number.POSITIVE_INFINITY, -2], -2, Number.POSITIVE_INFINITY],
  ["-Infinity among values", [4, Number.NEGATIVE_INFINITY, -2], Number.NEGATIVE_INFINITY, 4],
  [
    "Infinity alone",
    [Number.POSITIVE_INFINITY],
    Number.POSITIVE_INFINITY,
    Number.POSITIVE_INFINITY,
  ],
  [
    "-Infinity alone",
    [Number.NEGATIVE_INFINITY],
    Number.NEGATIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
  ],
];

test.each(EXTENT_CASES)(
  "lowestOf and highestOf answer as Math.min and Math.max do: %s",
  (_name, values, lowest, highest) => {
    // `toBe` compares with `Object.is`, so it tells -0 from 0 and holds NaN equal to NaN.
    expect(Math.min(...values)).toBe(lowest);
    expect(Math.max(...values)).toBe(highest);
    expect(lowestOf(values)).toBe(lowest);
    expect(highestOf(values)).toBe(highest);
  }
);

test("lowestOf and highestOf answer over more values than a call takes as arguments", () => {
  // A spread passes each value as an argument, and an engine refuses a call of more arguments than
  // its stack holds: Bun 1.4.4 refuses `Math.min(...values)` past about 640,000 numbers and V8
  // (Node 24) past about 125,000, so a chart that spread a busy series' values into it threw
  // instead of drawing. Two million numbers, each of -1,000,000 to 999,999 once (7919 shares no
  // factor with 2,000,000), the lowest and the highest near the middle rather than at an end.
  const values = Array.from(
    { length: 2_000_000 },
    (_unused, index) => ((index * 7919 + 1_000_000) % 2_000_000) - 1_000_000
  );
  expect(lowestOf(values)).toBe(-1_000_000);
  expect(highestOf(values)).toBe(999_999);
});
