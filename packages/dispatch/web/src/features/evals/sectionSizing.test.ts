import { expect, test } from "bun:test";

import { COMPARE, evalItem, evalSeries, WINDOW } from "../../__tests__/evals-fixture";
import type { EvalListItem } from "../../api/types";
import {
  type ChartModel,
  type ChartRenderer,
  type EvalRanges,
  type EvalSeriesValues,
  everyEvalModel,
  everyEvalSizing,
} from "./chart-model";
import { PerDayLine, Timing } from "./chart-renderers";
import { layoutItemOf } from "./layout";
import {
  CI_CHARTS,
  ciChartModel,
  ciChartSizing,
  DEPLOY_CHARTS,
  deployChartModel,
  deployChartSizing,
  LEGION_CHARTS,
  legionChartModel,
  legionChartSizing,
  legionHeadline,
  legionHeadlineCount,
  legionRenderer,
} from "./sectionCharts";
import { sizedChart } from "./sectionSizes";

// What a section's box sizes each chart by (dispatch://INFRA-2918, the architect's (i),
// dispatch://INFRA-2918/comment/797ea6fe-22b8-4fa4-8614-7814688d2af0): a small model read from the
// eval's series with no chart model (`SizedChart`), which must say what the chart's model says
// of every word the box measures and every part it counts (`sizedChart` of the model, the box's
// reading before), for every kind the sections draw, whether the chart draws its days or not. The
// box reads the layout's shape of the eval (`layoutItemOf`, which Dispatch's layout view states
// the same: `layout.test.ts`), so a box sized from either view is the chart's model's.

/** A series' variants: its figures beside a compare range that holds a value, one that holds
 *  none, one whose value lies past the window's length, an input that has not begun, and a
 *  window that starts before its input. */
const VARIANTS = ["compared", "empty", "outside", "none", "late"] as const;

/** Series `name` in `unit` stating each of `ids`, as `variant` says. */
function series(
  name: string,
  unit: string,
  ids: readonly string[],
  variant: (typeof VARIANTS)[number]
): EvalSeriesValues {
  const stated = Object.fromEntries(ids.map((id, index) => [id, index + 1.5]));
  const before = Object.fromEntries(ids.map((id, index) => [id, index + 1]));
  if (variant === "none") return evalSeries(name, unit, { data_since: null, is_primary: true });
  return evalSeries(name, unit, {
    change:
      variant === "compared"
        ? Object.fromEntries(ids.map((id, index) => [id, index % 2 === 0 ? 0.5 : null]))
        : null,
    compare: variant === "compared" ? before : null,
    compare_days:
      variant === "compared"
        ? [{ day: "2026-10-30", statistics: before }]
        : variant === "outside"
          ? [{ day: "2026-10-20", statistics: before }]
          : [],
    data_since: variant === "late" ? "2026-11-02" : "2026-09-01",
    days: [{ day: "2026-11-02", statistics: stated }],
    is_primary: true,
    via_repository: variant === "compared" ? 2 : 0,
    window: stated,
  });
}

/** `item` judged by a target on `judge`. */
function judged(item: EvalListItem, judge: string): EvalListItem {
  return {
    ...item,
    verdict: {
      direction: "lower_better",
      inclusive: true,
      judges: [{ judge, met: true, value: 1.5 }],
      met: true,
      target: 2,
    },
  };
}

/** The ranges a view answers: with a compare range, and with none. */
const RANGES: readonly EvalRanges[] = [
  { compare: COMPARE, window: WINDOW },
  { compare: null, window: WINDOW },
];

/** What the box read of a chart's model, null for none. */
const read = (model: ChartModel | null, renderer: ChartRenderer) =>
  model === null ? null : sizedChart(model, renderer);

const NOW = Date.parse("2026-11-20T00:00:00Z");

test("a Legion chart's sizing is its model's, by day and by role, with its headline's count", () => {
  for (const chart of LEGION_CHARTS) {
    for (const variant of VARIANTS) {
      const values =
        chart.by === "day"
          ? chart.series.map((one) =>
              series(
                one.name,
                "hours",
                one.spec.statistics.map(({ id }) => id),
                variant
              )
            )
          : [...chart.roles, ...(chart.noRole === undefined ? [] : [chart.noRole])].map((role) =>
              series(
                role.name,
                "hours",
                chart.spec.statistics.map(({ id }) => id),
                variant
              )
            );
      // A step the deployment defines, drawn by phase time's chart as a bar of its own.
      const item = evalItem(chart.slug, "legion", [
        ...values,
        ...(chart.by === "role" ? [series("designer", "hours", ["hours"], variant)] : []),
      ]);
      for (const ranges of RANGES) {
        const label = `${chart.slug} ${variant} ${ranges.compare === null ? "alone" : "compared"}`;
        const layoutItem = layoutItemOf(item, ranges);
        const sized = legionChartSizing(chart, layoutItem, ranges, "all");
        for (const days of [false, true]) {
          const model = legionChartModel(chart, item, ranges, "all", NOW, days);
          expect(sized, label).toEqual(read(model, legionRenderer(chart)));
          expect(legionHeadlineCount(chart, item, "all"), label).toEqual(
            model === null ? null : (legionHeadline(chart, model, "all")?.count ?? null)
          );
          expect(legionHeadlineCount(chart, layoutItem, "all"), label).toEqual(
            legionHeadlineCount(chart, item, "all")
          );
        }
      }
    }
  }
});

test("a CI chart's sizing is its model's", () => {
  const timing = ["median", "p90", "n", "success_rate", "success", "failure", "cancelled"];
  for (const chart of CI_CHARTS) {
    for (const variant of VARIANTS) {
      const item = evalItem(chart.slug, "ci", [series("minutes", "minutes", timing, variant)]);
      for (const ranges of RANGES) {
        const sized = ciChartSizing(layoutItemOf(item, ranges), ranges, chart.title);
        for (const days of [false, true]) {
          expect(sized, `${chart.slug} ${variant}`).toEqual(
            read(ciChartModel(item, ranges, chart.title, NOW, days), Timing)
          );
        }
      }
    }
  }
});

test("a delivery chart's sizing is its model's, judged by a target or by none", () => {
  for (const chart of DEPLOY_CHARTS) {
    const ids = chart.spec.statistics.map(({ id }) => id);
    for (const variant of VARIANTS) {
      const plain = evalItem(chart.slug, "delivery", [
        series(chart.series, "minutes", ids, variant),
      ]);
      for (const item of [plain, judged(plain, `${chart.series}.${ids[0] ?? ""}`)]) {
        for (const ranges of RANGES) {
          const sized = deployChartSizing(chart, layoutItemOf(item, ranges), ranges);
          for (const days of [false, true]) {
            expect(sized, `${chart.slug} ${variant}`).toEqual(
              read(deployChartModel(chart, item, ranges, NOW, days), chart.renderer)
            );
          }
        }
      }
    }
  }
});

test("an eval no section draws by name sizes as its model, logged or computed, listed or not", () => {
  for (const variant of VARIANTS) {
    const item = evalItem("widget-size", "experiment", [
      { ...series("widgets", "", ["value", "n"], variant), agg: "last" },
      {
        ...series("bytes", "bytes", ["median", "p90"], variant),
        agg: "quantile",
        is_primary: false,
      },
      { ...series("hidden", "", ["value"], variant), listed: false },
    ]);
    for (const one of [item, judged(item, "widgets.value"), evalItem("empty", "experiment", [])]) {
      for (const ranges of RANGES) {
        const sized = everyEvalSizing(ranges, layoutItemOf(one, ranges));
        for (const days of [false, true]) {
          expect(sized, `${one.definition.slug} ${variant}`).toEqual(
            read(everyEvalModel(ranges, one, NOW, days), PerDayLine)
          );
        }
      }
    }
  }
});
