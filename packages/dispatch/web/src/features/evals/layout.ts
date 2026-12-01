// An eval of the evals view as the layout view states it (`evals-layout`, dispatch://INFRA-2918):
// the fields the Evals tab's boxes are sized from, cut down from the list's item, with the two
// facts a box reads of a series' per-day arrays, which the layout does not carry. Every box
// function reads the layout's shape, so a box sized from the evals view is sized from this, and
// one sized from the layout view from Dispatch's own: `evalLayoutOf` (api/evals_layout.go) states
// the same, and `layout.test.ts` holds the two to each other against the contract fixtures. Pure.
import type { EvalLayoutItem, EvalLayoutSeries, EvalListItem } from "../../api/types";
import { DAY_MS } from "../delivery/lib/window";
import { type EvalRange, type EvalRanges, type EvalSeriesValues, utcDayStart } from "./chart-model";

/** The sorted ids of the statistics any of `days` states, a statistic whose value is null among
 *  them: what a chart of the series offers a person to pick from (`day_statistics`). Empty for
 *  none. */
function dayStatisticsOf(days: EvalSeriesValues["days"]): string[] {
  const ids = new Set<string>();
  for (const day of days ?? []) {
    for (const id of Object.keys(day.statistics ?? {})) ids.add(id);
  }
  return [...ids].sort();
}

/** Whether, and where, the compare range states a value, as a chart lays it against the window
 *  (`compare_stated`): null where `days`, the series' compare days, is null (the answer names no
 *  compare range); else the sorted ids of the statistics that some day of the compare range holds
 *  a value of, counting only the days at an offset from the compare range's first day of at least
 *  0 and under the shorter of the two ranges' lengths, and the last point of a day where it has
 *  two. */
function compareStatedOf(
  days: EvalSeriesValues["compare_days"],
  window: EvalRange,
  compare: EvalRange | null
): string[] | null {
  if (days === null) return null;
  const stated = new Set<string>();
  if (compare !== null) {
    const last = new Map<string, EvalSeriesValues["window"]>();
    for (const point of days) last.set(point.day, point.statistics);
    const first = utcDayStart(Date.parse(compare.from));
    const span = Math.min(window.days, compare.days);
    for (const [day, statistics] of last) {
      const at = (Date.parse(`${day}T00:00:00Z`) - first) / DAY_MS;
      if (!Number.isInteger(at) || at < 0 || at >= span) continue;
      for (const [id, value] of Object.entries(statistics ?? {})) {
        if ((value ?? null) !== null) stated.add(id);
      }
    }
  }
  return [...stated].sort();
}

/** One series of the list as the layout states it, over the window and the compare range the
 *  list answered. */
function layoutSeriesOf(
  values: EvalSeriesValues,
  window: EvalRange,
  compare: EvalRange | null
): EvalLayoutSeries {
  return {
    agg: values.agg,
    change: values.change,
    compare: values.compare,
    compare_stated: compareStatedOf(values.compare_days, window, compare),
    data_since: values.data_since,
    day_statistics: dayStatisticsOf(values.days),
    listed: values.listed,
    narrowed: values.narrowed,
    series: values.series,
    unit: values.unit,
    via_repository: values.via_repository,
    window: values.window,
  };
}

/** Each item's layout, the window and the compare range it was read over, kept by the item: an
 *  item no delta moves is read once, however often a box asks. */
const adapted = new WeakMap<
  EvalListItem,
  {
    readonly compare: EvalRange | null;
    readonly layout: EvalLayoutItem;
    readonly window: EvalRange;
  }
>();

/**
 * The layout of `item`, an eval of an evals view that answered `ranges`: its id, the fields of its
 * definition a box reads, its verdict, and each series cut down to what a box reads of it
 * (`layoutSeriesOf`). It carries no `card`: a card draws from the evals view's own item once that
 * view has landed. The same object for the same item over the same window and compare range,
 * which a delta that moves neither leaves as they were, so a box built from it once is not built
 * again.
 */
export function layoutItemOf(item: EvalListItem, { compare, window }: EvalRanges): EvalLayoutItem {
  const kept = adapted.get(item);
  if (kept !== undefined && kept.window === window && kept.compare === compare) return kept.layout;
  const { definition } = item;
  const layout: EvalLayoutItem = {
    card: null,
    definition: {
      kind: definition.kind,
      name: definition.name,
      slug: definition.slug,
      source: definition.source,
      unit: definition.unit,
    },
    id: item.id,
    series: (item.series ?? []).map((values) => layoutSeriesOf(values, window, compare)),
    verdict: item.verdict,
  };
  adapted.set(item, { compare, layout, window });
  return layout;
}
