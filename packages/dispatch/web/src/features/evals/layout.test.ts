import { expect, test } from "bun:test";
import layoutSnapshot from "../../../../../contracts/fixtures/live/evals_layout_snapshot.json";
import evalsSnapshot from "../../../../../contracts/fixtures/live/evals_snapshot.json";
import { COMPARE, evalItem, evalSeries, evalsAnswer, WINDOW } from "../../__tests__/evals-fixture";
import type { EvalLayoutItem, EvalLayoutResponse, EvalListResponse } from "../../api/types";
import { type EvalRange, type EvalSeriesValues, primarySeries } from "./chart-model";
import { layoutItemOf } from "./layout";

// An eval of the evals view as the layout view states it (dispatch://INFRA-2918): the page sizes
// its boxes from either, so the two derivations, Dispatch's (`evalLayoutOf`, api/evals_layout.go)
// and this module's, must state the same of every eval.

// The contract fixtures the server's own test writes: the evals view's snapshot, and the layout
// view's snapshot of the very same evals (TestTheLiveFixturesAreWhatTheDiffWrites).
const evals = evalsSnapshot.body as unknown as EvalListResponse;
const layout = layoutSnapshot.body as unknown as EvalLayoutResponse;

test("layoutItemOf is the server's layout item for every eval of the contract fixture", () => {
  const items = evals.items ?? [];
  expect(items.length).toBeGreaterThan(0);
  expect((layout.items ?? []).map((item) => item.id)).toEqual(items.map((item) => item.id));
  expect(layout.window).toEqual(evals.window);
  expect(layout.compare).toEqual(evals.compare);
  items.forEach((item, at) => {
    const served = layout.items?.[at] as EvalLayoutItem;
    // A card is carried only for an eval the query names: the page draws a card from the evals
    // view's own item once that view has landed, so the adapted item carries none.
    expect(layoutItemOf(item, evals), item.id).toEqual({ ...served, card: null });
  });
});

test("the card of the contract fixture is the primary series of its eval in the evals view", () => {
  const carded = (layout.items ?? []).filter((item) => item.card !== null);
  expect(carded.length).toBeGreaterThan(0);
  for (const item of carded) {
    const listed = evals.items?.find((candidate) => candidate.id === item.id);
    if (listed === undefined) throw new Error(`the evals fixture holds no ${item.id}`);
    expect(item.card, item.id).toEqual(primarySeries(listed) ?? null);
  }
});

const RANGE: EvalRange = { days: 3, from: "2026-11-01T00:00:00Z", to: "2026-11-04T00:00:00Z" };
const BEFORE: EvalRange = { days: 3, from: "2026-10-29T00:00:00Z", to: "2026-11-01T00:00:00Z" };

/** The layout of one series stating `overrides`, read over `window` and `compare`. */
function seriesOf(
  overrides: Partial<EvalSeriesValues>,
  window: EvalRange = RANGE,
  compare: EvalRange | null = BEFORE
) {
  const item = evalItem("widget-size", "experiment", [evalSeries("value", "count", overrides)]);
  return layoutItemOf(item, { compare, window }).series?.[0];
}

test("day_statistics is the sorted ids any day of the window states, a null value among them", () => {
  expect(seriesOf({})?.day_statistics).toEqual([]);
  expect(
    seriesOf({
      days: [
        { day: "2026-11-01", statistics: { n: null, median: 3 } },
        { day: "2026-11-02", statistics: null },
        { day: "2026-11-03", statistics: { p90: 9, median: null } },
      ],
    })?.day_statistics
  ).toEqual(["median", "n", "p90"]);
});

test("compare_stated is null where the series has no compare days, whatever the answer's ranges say", () => {
  expect(seriesOf({ compare_days: null })?.compare_stated).toBeNull();
  expect(seriesOf({ compare_days: null }, RANGE, null)?.compare_stated).toBeNull();
});

test("compare_stated is empty for compare days that state nothing, or that no compare range reads", () => {
  expect(seriesOf({ compare_days: [] })?.compare_stated).toEqual([]);
  expect(
    seriesOf({ compare_days: [{ day: "2026-10-29", statistics: { median: 4 } }] }, RANGE, null)
      ?.compare_stated
  ).toEqual([]);
  expect(
    seriesOf({
      compare_days: [
        { day: "2026-10-29", statistics: null },
        { day: "2026-10-30", statistics: { median: null, n: null } },
      ],
    })?.compare_stated
  ).toEqual([]);
});

test("compare_stated is the sorted ids some day of the compare range states a value of", () => {
  expect(
    seriesOf({
      compare_days: [
        { day: "2026-10-29", statistics: { p90: 8, median: null } },
        { day: "2026-10-31", statistics: { n: 2, median: null } },
      ],
    })?.compare_stated
  ).toEqual(["n", "p90"]);
});

test("compare_stated counts only the days at an offset the shorter range holds, from the compare range's first day", () => {
  const days: NonNullable<EvalSeriesValues["compare_days"]> = [
    // The day before the range, its first day, its last, and the day after it.
    { day: "2026-10-28", statistics: { before: 1 } },
    { day: "2026-10-29", statistics: { first: 1 } },
    { day: "2026-10-31", statistics: { last: 1 } },
    { day: "2026-11-01", statistics: { after: 1 } },
  ];
  expect(seriesOf({ compare_days: days })?.compare_stated).toEqual(["first", "last"]);
  // A window of two days reads two days of a compare range of three.
  expect(seriesOf({ compare_days: days }, { ...RANGE, days: 2 })?.compare_stated).toEqual([
    "first",
  ]);
  // A compare range of two days reads two days of a window of three.
  expect(seriesOf({ compare_days: days }, RANGE, { ...BEFORE, days: 2 })?.compare_stated).toEqual([
    "first",
  ]);
});

test("compare_stated keeps the last point of a day that has two", () => {
  const twice = (first: Record<string, number | null>, last: Record<string, number | null>) =>
    seriesOf({
      compare_days: [
        { day: "2026-10-30", statistics: first },
        { day: "2026-10-30", statistics: last },
      ],
    })?.compare_stated;
  expect(twice({ median: 4, n: 1 }, { median: null, n: 1 })).toEqual(["n"]);
  expect(twice({ median: null }, { median: 4 })).toEqual(["median"]);
});

test("a series' other fields are the list's own", () => {
  const values = evalSeries("minutes", "minutes", {
    agg: "quantile",
    change: { median: 1 },
    compare: { median: 5 },
    compare_days: [{ day: "2026-10-30", statistics: { median: 5 } }],
    data_since: "2026-09-01",
    days: [{ day: "2026-11-02", statistics: { median: 6 } }],
    narrowed: ["author"],
    via_repository: 3,
    window: { median: 6 },
  });
  const item = evalItem("merge-to-production", "delivery", [values]);
  expect(layoutItemOf(item, { compare: COMPARE, window: WINDOW })).toEqual({
    card: null,
    definition: {
      kind: "delivery",
      name: "merge-to-production",
      slug: "merge-to-production",
      source: "computed",
      unit: "minutes",
    },
    id: "ACME/merge-to-production",
    series: [
      {
        agg: "quantile",
        change: { median: 1 },
        compare: { median: 5 },
        compare_stated: ["median"],
        data_since: "2026-09-01",
        day_statistics: ["median"],
        listed: true,
        narrowed: ["author"],
        series: "minutes",
        unit: "minutes",
        via_repository: 3,
        window: { median: 6 },
      },
    ],
    verdict: null,
  });
  // An eval with no series states none, as the server's list of none is `[]`, not null.
  expect(
    layoutItemOf(evalItem("empty", "experiment", []), { compare: null, window: WINDOW }).series
  ).toEqual([]);
});

test("an item is read once for the same window and compare range, and again for another", () => {
  const item = evalItem("widget-size", "experiment", [evalSeries("value", "count", {})]);
  const answer = evalsAnswer([item]);
  const once = layoutItemOf(item, answer);
  expect(layoutItemOf(item, answer)).toBe(once);
  expect(layoutItemOf(item, { compare: answer.compare, window: answer.window })).toBe(once);
  const moved = layoutItemOf(item, { compare: null, window: answer.window });
  expect(moved).not.toBe(once);
  expect(layoutItemOf(item, { compare: null, window: answer.window })).toBe(moved);
});
