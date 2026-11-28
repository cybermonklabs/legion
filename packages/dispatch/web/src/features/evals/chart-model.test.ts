import { expect, test } from "bun:test";

import { COMPARE, evalItem, evalSeries, WINDOW } from "../../__tests__/evals-fixture";
import type { EvalListItem } from "../../api/types";
import { type ChartModel, dayChartModel, type EvalRange, everyEvalModel } from "./chart-model";

// A chart's series read without its days (`chartSeries`'s `days` off), as a section's box draws
// it before the section's code has loaded (dispatch://INFRA-2918, T33): everything a chart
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
