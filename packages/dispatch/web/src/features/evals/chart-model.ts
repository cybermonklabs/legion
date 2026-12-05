// The model an eval chart draws (dispatch://INFRA-2918/artifact/plan-md, D4): each series of an
// eval read as the values a chart draws of it, each with its label, its state and its note, the
// window's figures beside them, and, where the header names a compare range, each value's compare
// value and its change. Every chart of the Evals tab, a section's or a card's, draws one through
// `EvalChart`, so "no data" (never 0), "no data before <day>" and an input that has not begun
// (spec R18) and the default-repository note (spec R15) read the same wherever a number is. Pure.
import type { ComponentType } from "react";

import type {
  EvalItemRow,
  EvalLayoutItem,
  EvalLayoutSeries,
  EvalListItem,
  EvalListResponse,
} from "../../api/types";
import { formatMinutes, pct } from "../delivery/lib/format";
import {
  type Judge,
  judgeFigure,
  ownVerdict,
  type Span,
  type Target,
  type WriteFigure,
} from "../delivery/lib/target";
import { DAY_MS, lastUtcDate, utcDate } from "../delivery/lib/window";

/** One series of an eval as the list read and the evals view answer it. */
export type EvalSeriesValues = NonNullable<EvalListItem["series"]>[number];
/** A range of whole UTC days, as an eval read names its window and its compare range. */
export type EvalRange = EvalListResponse["window"];
/** What a chart model reads of an evals answer: its window and its compare range (null for none),
 *  which stay the same objects across a delta of the view that moves neither, so a reader keyed on
 *  them builds a model again only when its own eval or one of them moved. */
export type EvalRanges = Pick<EvalListResponse, "window" | "compare">;
type EvalVerdict = NonNullable<EvalListItem["verdict"]>;
type Statistics = NonNullable<EvalSeriesValues["window"]>;

/** What a value with nothing to measure reads: never 0 (spec R5). */
export const NO_DATA = "no data";

/** How a drawn value reads: met or missed by its own verdict against the eval's target, plain
 *  where no target judges it, absent where there is nothing to measure. */
export type ValueState = "met" | "missed" | "plain" | "absent";

/** One number a chart draws, as it draws it. */
export interface ChartValue {
  /** Null: nothing to measure. */
  readonly value: number | null;
  /** The number as written: "4.2/day", "45m", or `NO_DATA`. */
  readonly label: string;
  readonly state: ValueState;
  /** What the value says of itself beside its number: "so far" on a day the window ends inside. */
  readonly note: string | null;
}

/** One statistic a chart draws of a series: a column of its table. */
export interface ChartStatistic {
  /** Its name among the series' statistics, "median". */
  readonly id: string;
  /** Its column's header, "Median". */
  readonly label: string;
}

/** One place on a chart's axis, a day of the window or the window itself: each statistic's value
 *  there, the compare range's value at the same place and the change from it to the value, both
 *  by statistic and both null where the header names no compare range. */
export interface ChartPoint {
  /** The day (YYYY-MM-DD), or `window` for the window's own figures. */
  readonly x: string;
  readonly label: string;
  /** A day the window ends inside, so its values are of the day so far. */
  readonly partial: boolean;
  readonly values: Readonly<Record<string, ChartValue>>;
  readonly compare: Readonly<Record<string, ChartValue>> | null;
  readonly change: Readonly<Record<string, ChartValue>> | null;
}

/** A series' figures over the whole window, for a chart that draws none of them. */
export const NO_WINDOW_FIGURES: ChartPoint = {
  change: null,
  compare: null,
  label: "Window",
  partial: false,
  values: {},
  x: "window",
};

/** One series of a chart. */
export interface ChartSeries {
  /** The series' name in the eval, which every value it draws names (`data-series`). */
  readonly name: string;
  readonly label: string;
  readonly unit: string;
  /** What its per-day counts count, "PRs": a day's title says "12 PRs". */
  readonly noun: string;
  /** Every statistic the chart's table holds of it, in its columns' order. */
  readonly statistics: readonly ChartStatistic[];
  /** The statistics whose window figures stand beside the chart, the first the largest. */
  readonly headline: readonly string[];
  /** The window's own figures. */
  readonly window: ChartPoint;
  /** Every day of the window, oldest first, a day with no row of the series included; none for a
   *  series read without its days (`chartSeries`'s `days`). */
  readonly points: readonly ChartPoint[];
  /** Whether the compare range holds no value of the series at any day the chart draws, for a
   *  series read without its days, whose `points` cannot say it; absent, its points say it. */
  readonly compareEmpty?: boolean;
  /** "no data before <day>" for a window that starts before the series' first input day, and
   *  "its input has not begun" for a series with none (spec R18); null otherwise. */
  readonly dataNote: string | null;
  /** "<n> by default repository" where the window counts rows that reached the project through
   *  its default repository (spec R15); null where it counts none. */
  readonly repositoryNote: string | null;
  /** The target that judges its figures, null for none. */
  readonly target: Target;
}

/** What a chart's table calls the places on its axis. */
export interface ChartAxis {
  readonly label: string;
  readonly one: string;
  readonly many: string;
}

/** Every day-by-day chart's axis. */
export const DAY_AXIS: ChartAxis = { label: "Day", one: "day", many: "days" };

/** Everything one chart draws: its series, and the controls it takes. */
export interface ChartModel {
  /** The chart's name, which every value it draws names (`data-chart`): the eval's slug where the
   *  chart draws one eval. */
  readonly name: string;
  /** Which renderer draws it (`data-chart-kind`). */
  readonly kind: string;
  readonly title: string;
  readonly axis: ChartAxis;
  readonly series: readonly ChartSeries[];
  /** The compare range the header names, null where it is off. */
  readonly compareRange: EvalRange | null;
  /** Whether the chart takes the compare control: every kind but `pending`, and not the merge
   *  timeline, which spec R7 exempts. */
  readonly comparable: boolean;
}

/** What draws a chart's graph: its model, whether the compare range is shown, and whether it draws
 *  its marks or only its frame (`drawn`). */
export interface ChartRendererProps {
  readonly model: ChartModel;
  readonly compare: boolean;
  /** False: only the chart's frame, the elements it draws at the size it draws them with no bar,
   *  line, point or legend swatch in them, while the section around holds its charts back
   *  (`ChartsDrawn`). A renderer with no frame of its own draws whole either way. Absent: drawn. */
  readonly drawn?: boolean;
}

/** A renderer of one kind of chart. */
export type ChartRenderer = ComponentType<ChartRendererProps>;

/** A compare legend's words over `range`, with ": no data" where the range holds no value the
 *  chart draws (`empty`). */
function legendWords(range: EvalRange, empty: boolean): string {
  return `compare ${utcDate(range.from)} to ${lastUtcDate(range.to)}${empty ? ": no data" : ""}`;
}

/** The words of a chart's compare legend while its compare range is shown (`compare`): the
 *  range's days, then ": no data" where it holds no value of any series at any day the chart
 *  draws; null while it is hidden, or where the chart has none. A chart and its section's box
 *  (`sectionSizes.ts`) read them alike. */
export function compareLegend(model: ChartModel, compare: boolean): string | null {
  const range = model.comparable ? model.compareRange : null;
  if (!compare || range === null) return null;
  const empty = model.series.every(
    (series) =>
      series.compareEmpty ??
      series.points.every((point) =>
        Object.values(point.compare ?? {}).every((value) => value.value === null)
      )
  );
  return legendWords(range, empty);
}

/** One of a series' window figures beside its chart: its value, the first of them drawn largest
 *  (`lead`), its label, and its change from the compare range while that is shown. */
export interface SeriesFigure {
  readonly id: string;
  readonly value: ChartValue;
  readonly lead: boolean;
  readonly label: string;
  readonly change: string | null;
}

/** The window figures a chart draws of `series`, its compare range shown or not (`compare`): each
 *  of its headline's statistics it holds a figure of. A chart and its section's box read them
 *  alike. */
export function seriesFigures(series: ChartSeries, compare: boolean): SeriesFigure[] {
  return series.headline.flatMap((id, index) => {
    const value = series.window.values[id];
    if (value === undefined) return [];
    const change = compare ? series.window.change?.[id] : undefined;
    const label = series.statistics.find((statistic) => statistic.id === id)?.label ?? id;
    return [
      {
        change:
          change === undefined ? null : changeWords(change.value === null ? null : change.label),
        id,
        label: label.toLowerCase(),
        lead: index === 0,
        value,
      },
    ];
  });
}

/** The statistics a count names, written as the whole number it is. */
const COUNTS: ReadonlySet<string> = new Set([
  "n",
  "success",
  "failure",
  "cancelled",
  "deploys",
  "with_prs",
  "concluded",
  "reached_production",
  "confirmed",
  "pending",
  "rejected",
  "failed",
  "restoring",
  "not_restored",
  "total",
  "reverts",
  "issues",
  "children",
  "sent_back",
  "confirmed_or_pending",
]);

/** The statistics a share names, written as a percentage. */
const SHARES: ReadonlySet<string> = new Set(["rate", "share", "success_rate", "idle_share"]);

/** The statistics a rate a day names. */
const PER_DAY: ReadonlySet<string> = new Set(["per_day", "with_prs_per_day"]);

/** How a value of `statistic`, of a series in `unit`, is written, with `extra` decimals past its
 *  usual ones where a toned figure takes them (`lib/target.ts`'s `judgeFigure`). A count is the
 *  whole number it is whatever its series' unit: a ratio series' `failed` counts deploys, not a
 *  share of them. Minutes by the one duration rule (`durationText`: "4.6m" under ten minutes,
 *  "45m", "3.5h", "2.1d"); hours with a space before the unit, so a figure in hours is never read
 *  back as minutes when its decimals are judged. */
export function writerOf(unit: string, statistic: string): (value: number) => WriteFigure {
  if (PER_DAY.has(statistic)) return (value) => (extra) => `${value.toFixed(1 + extra)}/day`;
  if (COUNTS.has(statistic)) return (value) => () => `${value}`;
  if (SHARES.has(statistic) || unit === "ratio") return (value) => (extra) => pct(value, 1 + extra);
  if (unit === "minutes") return (value) => (extra) => formatMinutes(value, extra);
  if (unit === "hours") return (value) => (extra) => `${value.toFixed(1 + extra)} h`;
  return (value) => (extra) =>
    Number.isInteger(value) ? `${value}` : `${Number(value.toFixed(2 + extra))}`;
}

/** A change from a compare value to a value, written with its sign. */
export function changeLabel(write: (value: number) => WriteFigure, change: number): string {
  if (change === 0) return "no change";
  return `${change > 0 ? "+" : "\u2212"}${write(Math.abs(change))(0)}`;
}

/** What a figure's change from the compare range says: `label`, the change written, or that
 *  there is none to compare where null. */
function changeWords(label: string | null): string {
  return label === null ? "no change to compare" : `${label} vs compare`;
}

/** Every value with nothing to measure: one object, read by every chart. */
export const ABSENT: ChartValue = { value: null, label: NO_DATA, state: "absent", note: null };

/** "1 edge", "2 edges". */
export function plural(count: number, one: string): string {
  return `${count} ${one}${count === 1 ? "" : "s"}`;
}

/** A time as a chart's table names it, to the minute. */
export function timeLabel(ms: number): string {
  return `${new Date(ms).toISOString().slice(0, 16).replace("T", " ")} UTC`;
}

/** The lowest of `values`, as `Math.min(...values)` answers it: `Infinity` where there is none,
 *  `NaN` where one is `NaN`, and `-0` below `0`. A spread passes each value as an argument, and an
 *  engine refuses a call of more arguments than its stack holds, so a spread of a busy series'
 *  values throws where this loop answers. */
export function lowestOf(values: readonly number[]): number {
  let lowest = Number.POSITIVE_INFINITY;
  for (const value of values) lowest = Math.min(lowest, value);
  return lowest;
}

/** The highest of `values`, as `Math.max(...values)` answers it: `-Infinity` where there is none,
 *  `NaN` where one is `NaN`, and `0` above `-0`; a loop for the reason `lowestOf` is one. */
export function highestOf(values: readonly number[]): number {
  let highest = Number.NEGATIVE_INFINITY;
  for (const value of values) highest = Math.max(highest, value);
  return highest;
}

/** What writes the label of one statistic's values in one place of a series (`chartSeries`): one
 *  function a statistic and a place, shared by every value it writes. */
type LabelWriter = (value: number) => string;

/** A value whose label is written the first time it is read (by a chart's table, its figures or a
 *  title), not as its chart is built: a chart of 84 days builds three values a day of each of its
 *  statistics, and its graph reads none of their labels (dispatch://INFRA-2918). Its writer is its
 *  statistic's (`LabelWriter`), so a value holds no function of its own but its label's reader. */
function writtenWhenRead(
  value: number,
  state: ValueState,
  note: string | null,
  write: LabelWriter
): ChartValue {
  let label: string | undefined;
  return {
    get label() {
      label ??= write(value);
      return label;
    },
    note,
    state,
    value,
  };
}

/** A statistic of a series as a target names what it judges, `<series>.<stat>`. A delivery
 *  target's judges are an enum in the contract; an eval's verdict may judge any statistic of its
 *  series, which is judged the same way, by its name. */
export function judgeOf(series: string, statistic: string): Judge {
  return `${series}.${statistic}` as Judge;
}

/** An eval's verdict as the target its figures are judged by (`lib/target.ts`), or null where the
 *  eval has none: the list read answers a verdict's target, direction, inclusiveness and the
 *  statistics it judges, the shape of a delivery target. */
export function targetOf(verdict: EvalVerdict | null): Target {
  if (verdict === null) return null;
  return {
    direction: verdict.direction === "higher_better" ? "higher_better" : "lower_better",
    inclusive: verdict.inclusive,
    judges: (verdict.judges ?? []).map((judge) => judge.judge as Judge),
    value: verdict.target,
  };
}

/** The series an eval is judged by and a card draws: its primary listed series, else its first
 *  listed one. A card the layout view draws (`card`) holds that one series alone. */
export function primarySeries(item: {
  readonly series: readonly EvalSeriesValues[] | null;
}): EvalSeriesValues | undefined {
  const listed = (item.series ?? []).filter((series) => series.listed);
  return listed.find((series) => series.is_primary) ?? listed[0];
}

/** The days of the ranges read last (`daysOf`), by range, at most DAYS_KEPT of them: every series
 *  of a view is drawn over the view's one window and one compare range, so a page draws its few
 *  ranges' days once rather than once a series (dispatch://INFRA-2918). */
const DAYS_KEPT = 8;
const keptDays = new Map<string, readonly string[]>();

/** Every UTC day of a range, oldest first, as YYYY-MM-DD. */
function daysOf(range: EvalRange): readonly string[] {
  const key = `${range.from} ${range.to}`;
  const kept = keptDays.get(key);
  if (kept !== undefined) return kept;
  const days: string[] = [];
  for (let at = Date.parse(range.from); at < Date.parse(range.to); at += DAY_MS) {
    days.push(new Date(at).toISOString().slice(0, 10));
  }
  const oldest = keptDays.size >= DAYS_KEPT ? keptDays.keys().next() : undefined;
  if (oldest !== undefined && oldest.done !== true) keptDays.delete(oldest.value);
  keptDays.set(key, days);
  return days;
}

/** What a series says of its input over the window (spec R18): the day it began where the window
 *  starts before it, and that it has not begun where it has no such day. */
function dataNoteOf(dataSince: string | null, window: EvalRange): string | null {
  if (dataSince === null) return "its input has not begun";
  return utcDate(window.from) < dataSince ? `no data before ${dataSince}` : null;
}

/** What a series says of the rows the window counts that reached the project through its default
 *  repository (`viaRepository`): none where there are none. */
function repositoryNoteOf(viaRepository: number): string | null {
  return viaRepository > 0 ? `${viaRepository} by default repository` : null;
}

/** What a chart shows of one series: its label, every statistic its table holds, the headline
 *  figures beside it, and what its per-day counts count. */
export interface SeriesSpec {
  readonly label: string;
  readonly statistics: readonly ChartStatistic[];
  readonly headline: readonly string[];
  readonly noun?: string;
}

/** The answer a series is drawn from: the read's window and compare range, the target that judges
 *  the series' figures, and the present, which says which day the window ends inside. */
export interface SeriesContext {
  readonly window: EvalRange;
  readonly compare: EvalRange | null;
  readonly target: Target;
  readonly nowMs: number;
}

/** The start of the UTC day `ms` lies in, in milliseconds since the epoch: what `Date.parse`
 *  reads of that day's `YYYY-MM-DDT00:00:00Z` (`daysOf` names each day of a range so). */
export function utcDayStart(ms: number): number {
  return ms - (((ms % DAY_MS) + DAY_MS) % DAY_MS);
}

/** A series of an eval read as a chart draws it. Each day of the window is a point, a day with no
 *  row of the series reading "no data"; the compare range's days are drawn at the same offset from
 *  the window's first day (plan D6), its days past the window's length left out; a day the window
 *  ends inside is judged by no target, as the measures panel judged it. With `days` off, the
 *  series is read without its days: its window's figures and its notes as with them, no point,
 *  and whether its compare range holds a value at any day (`compareEmpty`), which is all a chart
 *  holding its marks back draws of it (an Evals tab section's box, `sectionBoxes.tsx`), at a
 *  fraction of the work. A day's change from the compare range is worked out the first time it
 *  is read, which only a chart's table does: a target card's graph draws a day's value and its
 *  compare value, never their change. Each statistic's labels are written by one function of
 *  each place (`LabelWriter`), shared by its values (dispatch://INFRA-2918). */
export function chartSeries(
  values: EvalSeriesValues,
  spec: SeriesSpec,
  context: SeriesContext,
  days = true
): ChartSeries {
  /** Each statistic's writers of its labels, one for each place a value of it stands (judged by
   *  `target` over `span`, or by nothing: its usual digits) and one for its change. */
  const statistics = spec.statistics.map(({ id }) => {
    const judged = judgeOf(values.series, id);
    const write = writerOf(values.unit, id);
    const label =
      (target: Target, span: Span): LabelWriter =>
      (value) =>
        judgeFigure(target, judged, span, value, write(value)).text;
    const plain = label(null, "day");
    return {
      change: (change: number) => changeLabel(write, change),
      // A value of a day the target judges.
      day: context.target === null ? plain : label(context.target, "day"),
      id,
      judged,
      // A day's own value where the window ends inside it, and every compare value.
      plain,
      window: label(context.target, "window"),
    };
  });
  type Writers = (typeof statistics)[number];
  const statisticsOf = (
    stats: Statistics | null | undefined,
    target: Target,
    span: Span,
    note: string | null,
    writer: (statistic: Writers) => LabelWriter
  ): Record<string, ChartValue> => {
    const drawn: Record<string, ChartValue> = {};
    for (const statistic of statistics) {
      const value = stats?.[statistic.id] ?? null;
      if (value === null) {
        drawn[statistic.id] = ABSENT;
        continue;
      }
      const met = target === null ? null : ownVerdict(target, statistic.judged, span, value);
      const state = met === null ? "plain" : met ? "met" : "missed";
      drawn[statistic.id] = writtenWhenRead(value, state, note, writer(statistic));
    }
    return drawn;
  };
  /** Each statistic's change from its value in `then` to its value in `now`, absent where either
   *  is. */
  const changes = (
    now: Readonly<Record<string, ChartValue>>,
    then: Readonly<Record<string, ChartValue>>
  ): Record<string, ChartValue> => {
    const changed: Record<string, ChartValue> = {};
    for (const { change, id } of statistics) {
      const value = now[id]?.value ?? null;
      const before = then[id]?.value ?? null;
      changed[id] =
        value === null || before === null
          ? ABSENT
          : writtenWhenRead(value - before, "plain", null, change);
    }
    return changed;
  };

  const windowDays = daysOf(context.window);
  const comparing = context.compare !== null && values.compare_days !== null;
  const compareDays = context.compare === null ? [] : daysOf(context.compare);
  const compareByDay = new Map<string, Statistics | null>();
  for (const point of values.compare_days ?? []) compareByDay.set(point.day, point.statistics);
  let points: ChartPoint[] = [];
  if (days) {
    const byDay = new Map<string, Statistics | null>();
    for (const point of values.days ?? []) byDay.set(point.day, point.statistics);
    const firstDay = Date.parse(context.window.from);
    points = windowDays.map((day, index): ChartPoint => {
      const partial = utcDayStart(firstDay + index * DAY_MS) + DAY_MS > context.nowMs;
      const own = partial
        ? statisticsOf(byDay.get(day), null, "day", "so far", (statistic) => statistic.plain)
        : statisticsOf(byDay.get(day), context.target, "day", null, (statistic) => statistic.day);
      const compareDay = compareDays[index];
      const compare = comparing
        ? statisticsOf(
            compareDay === undefined ? null : compareByDay.get(compareDay),
            null,
            "day",
            null,
            (statistic) => statistic.plain
          )
        : null;
      let change: Record<string, ChartValue> | null | undefined;
      return {
        x: day,
        label: day,
        partial,
        values: own,
        compare,
        get change() {
          if (change === undefined) change = compare === null ? null : changes(own, compare);
          return change;
        },
      };
    });
  }

  const windowValues = statisticsOf(
    values.window,
    context.target,
    "window",
    null,
    (statistic) => statistic.window
  );
  const windowCompare = comparing
    ? statisticsOf(values.compare, null, "day", null, (statistic) => statistic.plain)
    : null;
  // The window's change is the one the read answers, not one worked out from its figures.
  let windowChange: Record<string, ChartValue> | null = null;
  if (comparing) {
    windowChange = {};
    for (const { change, id } of statistics) {
      const value = values.change?.[id] ?? null;
      windowChange[id] = value === null ? ABSENT : writtenWhenRead(value, "plain", null, change);
    }
  }

  return {
    name: values.series,
    label: spec.label,
    unit: values.unit,
    noun: spec.noun ?? "values",
    statistics: spec.statistics,
    headline: spec.headline,
    window: {
      x: "window",
      label: "Window",
      partial: false,
      values: windowValues,
      compare: windowCompare,
      change: windowChange,
    },
    points,
    // What the points would say of the compare range: no value of any statistic at any of the
    // window's days, each the compare range's day at the same offset.
    ...(days
      ? {}
      : {
          compareEmpty:
            !comparing ||
            windowDays.every((_, index) => {
              const compareDay = compareDays[index];
              const stats = compareDay === undefined ? undefined : compareByDay.get(compareDay);
              return statistics.every(({ id }) => (stats?.[id] ?? null) === null);
            }),
        }),
    dataNote: dataNoteOf(values.data_since, context.window),
    repositoryNote: repositoryNoteOf(values.via_repository),
    target: context.target,
  };
}

/** One series a section's chart draws of an eval: its name in the eval, and how it shows. */
export interface ChartSeriesSpec {
  readonly name: string;
  readonly spec: SeriesSpec;
}

/** What names a section's chart of one eval: its name (`data-chart`, the eval's slug), its
 *  renderer's kind and its title. */
export interface ChartHead {
  readonly name: string;
  readonly kind: string;
  readonly title: string;
}

/** Each of `series` an eval holds (`held`, its series' values), in `series`' order, with its
 *  values; none it does not hold. */
function heldSeries<V extends { readonly series: string }>(
  held: readonly V[] | null | undefined,
  series: readonly ChartSeriesSpec[]
): { spec: SeriesSpec; values: V }[] {
  return series.flatMap(({ name, spec }) => {
    const values = held?.find((candidate) => candidate.series === name);
    return values === undefined ? [] : [{ spec, values }];
  });
}

/** A section's chart of `item`, one eval of `answer`, a day at a time: each of `series` the eval
 *  holds, judged by its verdict, over the answer's window and compare range; null where it holds
 *  none of them. With `days` off, each series is read without its days (`chartSeries`). */
export function dayChartModel(
  answer: EvalRanges,
  item: EvalListItem,
  head: ChartHead,
  series: readonly ChartSeriesSpec[],
  nowMs: number,
  days = true
): ChartModel | null {
  const context = {
    compare: answer.compare,
    nowMs,
    target: targetOf(item.verdict),
    window: answer.window,
  };
  const drawn = heldSeries(item.series, series).map(({ spec, values }) =>
    chartSeries(values, spec, context, days)
  );
  if (drawn.length === 0) return null;
  return {
    axis: DAY_AXIS,
    comparable: true,
    compareRange: answer.compare,
    kind: head.kind,
    name: head.name,
    series: drawn,
    title: head.title,
  };
}

/** What an eval is called on the page: its name, or its slug where it has none (an eval its first
 *  reading registered). */
export function evalName(item: {
  readonly definition: { readonly name: string; readonly slug: string };
}): string {
  return item.definition.name === "" ? item.definition.slug : item.definition.name;
}

/** A row's own number column `name` (an eval's rows behind a number, a job list's rows), null
 *  where it holds none. */
export function numberOf(row: EvalItemRow, name: string): number | null {
  const value = row.cols?.[name];
  return typeof value === "number" ? value : null;
}

/** A row's own text column `name`, "" where it holds none. */
export function textOf(row: EvalItemRow, name: string): string {
  const value = row.cols?.[name];
  return typeof value === "string" ? value : "";
}

/** What a statistic an eval's own fold states is called in a chart of an eval no section draws by
 *  name; one not listed here reads as the fold names it. */
const STATISTIC_LABELS: Readonly<Record<string, string>> = {
  max: "Max",
  mean: "Mean",
  median: "Median",
  n: "Count",
  p90: "p90",
  rate: "Rate",
  sum: "Sum",
  value: "Value",
};

/** The statistic a series' agg states first, as the server names a logged series' headline
 *  (`evals.HeadlineStatistic`): `value` for `last` and any agg not listed here. */
const AGG_HEADLINE: Readonly<Record<string, string>> = {
  max: "max",
  quantile: "median",
  ratio: "rate",
  sum: "sum",
  weighted_mean: "mean",
};

/** The statistics a drawn series answers, by name: its window's and every day's, a day's null
 *  among them. Each day's statistics are added in place: a series of 84 days would otherwise
 *  build a list of every day's names before the set (dispatch://INFRA-2918). */
function drawnAnswered(values: EvalSeriesValues): Set<string> {
  const answered = new Set(Object.keys(values.window ?? {}));
  for (const day of values.days ?? []) {
    if (day.statistics !== null) for (const id in day.statistics) answered.add(id);
  }
  return answered;
}

/** The statistics a box counts a series as answering: its window's and `day_statistics`, which
 *  the layout states in place of the days (`evalLayoutOf`), so the box's chart offers what the
 *  drawn one does (`drawnAnswered`). */
function sizedAnswered(values: EvalLayoutSeries): Set<string> {
  const answered = new Set(Object.keys(values.window ?? {}));
  for (const id of values.day_statistics ?? []) answered.add(id);
  return answered;
}

/** How a chart of an eval no section draws by name shows one of its series: every statistic the
 *  read answers of it (`answered`), led by one the eval's verdict judges of it (`judged`), else
 *  the one its agg states first, else the first by name; and its count beside the lead, where it
 *  has one. */
function everySeriesSpec(
  values: { readonly agg: string; readonly series: string; readonly unit: string },
  answered: ReadonlySet<string>,
  judged: readonly string[]
): SeriesSpec {
  const byName = [...answered].sort();
  const stated = AGG_HEADLINE[values.agg] ?? "value";
  const lead =
    judged.find((id) => answered.has(id)) ??
    (answered.has(stated) ? stated : (byName[0] ?? stated));
  // A series the read answers no statistic of yet has its agg's, which a logged fold always states.
  const counted = lead !== "n" && (answered.has("n") || answered.size === 0);
  const ids = [
    lead,
    ...byName.filter((id) => id !== lead && id !== "n"),
    ...(counted ? ["n"] : []),
  ];
  return {
    headline: counted ? [lead, "n"] : [lead],
    label: values.unit === "" ? values.series : `${values.series} (${values.unit})`,
    statistics: ids.map((id) => ({ id, label: STATISTIC_LABELS[id] ?? id })),
  };
}

/** The series a chart of `item`, an eval no section draws by name, draws (`everyEvalModel`):
 *  each listed one in the order the read answers them, led by a statistic its verdict judges,
 *  each series' statistics being the `answered` set of its own values. */
function everySeries<V extends EvalLayoutSeries | EvalSeriesValues>(
  item: { readonly series: readonly V[] | null; readonly verdict: EvalListItem["verdict"] },
  answered: (values: V) => ReadonlySet<string>
): ChartSeriesSpec[] {
  const judges = (item.verdict?.judges ?? []).map(({ judge }) => judge);
  return (item.series ?? [])
    .filter((values) => values.listed)
    .map((values) => {
      const prefix = `${values.series}.`;
      const judged = judges.flatMap((judge) =>
        judge.startsWith(prefix) ? [judge.slice(prefix.length)] : []
      );
      return { name: values.series, spec: everySeriesSpec(values, answered(values), judged) };
    });
}

/** A chart of `item`, an eval no section draws by name (a logged eval, or a computed one a later
 *  catalogue adds; plan D7), a day at a time: each listed series in the order the read answers
 *  them, the primary first, as a line of its leading statistic, judged by the eval's verdict, over
 *  the answer's window and compare range; null where it lists none. With `days` off, each series
 *  is read without its days (`chartSeries`). */
export function everyEvalModel(
  answer: EvalRanges,
  item: EvalListItem,
  nowMs: number,
  days = true
): ChartModel | null {
  return dayChartModel(
    answer,
    item,
    { kind: "line", name: item.definition.slug, title: evalName(item) },
    everySeries(item, drawnAnswered),
    nowMs,
    days
  );
}

/** What a box of `item`, an eval no section draws by name, sizes its chart by (`SizedChart`):
 *  the series `everyEvalModel` draws, read with no chart model, from the layout's. */
export function everyEvalSizing(answer: EvalRanges, item: EvalLayoutItem): SizedChart | null {
  return sizedDayChart(
    answer,
    item,
    { name: item.definition.slug, title: evalName(item) },
    everySeries(item, sizedAnswered)
  );
}

/** One place of a category chart: the eval's series it is (a Legion role's), and its label. */
export interface Category {
  readonly name: string;
  readonly label: string;
}

/**
 * A section's chart of `item` with one place per category over the whole window, each category one
 * series of the eval (a Legion role's bar), its window figures, compare values and changes as that
 * series states them (`chartSeries`'s window point), each statistic of `spec`, which each series
 * is read for without its days. The chart draws them as one series named `series`, whose places
 * are named by the eval's series (`data-x`); what the categories' series say of their input and of
 * the rows counted by default repository is the first's they share. Null where the eval holds
 * none of the categories.
 */
export function categoryChartModel(
  answer: EvalRanges,
  item: EvalListItem,
  head: ChartHead & { readonly axis: ChartAxis; readonly series: string },
  categories: readonly Category[],
  spec: SeriesSpec,
  nowMs: number
): ChartModel | null {
  const context = { compare: answer.compare, nowMs, target: null, window: answer.window };
  const drawn = categories.flatMap(({ name, label }) => {
    const values = item.series?.find((candidate) => candidate.series === name);
    if (values === undefined) return [];
    const one = chartSeries(values, spec, context, false);
    return [{ one, point: { ...one.window, x: name, label } }];
  });
  const first = drawn[0]?.one;
  if (first === undefined) return null;
  return {
    axis: head.axis,
    comparable: true,
    compareRange: answer.compare,
    kind: head.kind,
    name: head.name,
    series: [
      {
        dataNote: first.dataNote,
        headline: [],
        label: head.title,
        name: head.series,
        noun: first.noun,
        points: drawn.map(({ point }) => point),
        repositoryNote: first.repositoryNote,
        statistics: first.statistics,
        target: first.target,
        unit: first.unit,
        window: NO_WINDOW_FIGURES,
      },
    ],
    title: head.title,
  };
}

// ---------------------------------------------------------------------------------------------
// What a section's box sizes a chart by, read with no chart model

/** One of a series' window figures as its chart writes it (`seriesFigures`): its value's words,
 *  whether it is the first (drawn largest), its label and its change's words. */
export interface SizedFigure {
  readonly value: string;
  readonly lead: boolean;
  readonly label: string;
  readonly change: string | null;
}

/** One bar of a category chart as it writes it (`CategoryBars`): its label and its value. */
export interface SizedPlace {
  readonly label: string;
  readonly value: string;
}

/** One series of a chart as its section's box sizes it: its figures, its notes, its statistics
 *  (the first its graph draws, the rest naming phase time's segments), and a category chart's
 *  bars. */
export interface SizedSeries {
  readonly figures: readonly SizedFigure[];
  readonly dataNote: string | null;
  readonly repositoryNote: string | null;
  readonly statistics: readonly string[];
  readonly places: readonly SizedPlace[];
}

/** What a section's box reads of one chart as it first draws, its compare range shown wherever
 *  the header names one (`sectionSizes.ts`): the words that wrap, and how many series it draws.
 *  The box builds it from the eval's series alone (`sizedDayChart`, `sizedCategoryChart`), not
 *  from the chart's model (`chartSeries`), which holds every statistic of every place. */
export interface SizedChart {
  readonly name: string;
  readonly title: string;
  readonly comparable: boolean;
  readonly legend: string | null;
  readonly series: readonly SizedSeries[];
}

/** What a sized series reads of its answer: its window, its compare range, its target. */
type SizedContext = Pick<SeriesContext, "window" | "compare" | "target">;

/** Whether the compare range holds no value of any of `spec`'s statistics at any day of the
 *  window, each the compare range's day at the same offset (`chartSeries`'s `compareEmpty`): the
 *  layout states which statistics it does hold a value of (`compare_stated`, read over the
 *  series' own compare rows, the last of each day as the chart keeps it), and null where the
 *  series has no compare days. */
function compareEmptyOf(
  values: EvalLayoutSeries,
  spec: SeriesSpec,
  context: SizedContext
): boolean {
  const stated = values.compare_stated;
  if (context.compare === null || stated === null) return true;
  return !spec.statistics.some(({ id }) => stated.includes(id));
}

/** A series of `values` as `spec` draws it, sized (`SizedSeries`): its window figures in the
 *  words `chartSeries`' window point and `seriesFigures` write, read for its headline's statistics
 *  alone, each judged by `context`'s target, and its change while the compare range is shown. */
function sizedSeriesOf(
  values: EvalLayoutSeries,
  spec: SeriesSpec,
  context: SizedContext
): SizedSeries {
  const comparing = context.compare !== null && values.compare_stated !== null;
  return {
    dataNote: dataNoteOf(values.data_since, context.window),
    figures: spec.headline.flatMap((id, index) => {
      const statistic = spec.statistics.find((one) => one.id === id);
      if (statistic === undefined) return [];
      const write = writerOf(values.unit, id);
      const value = values.window?.[id] ?? null;
      const change = comparing ? (values.change?.[id] ?? null) : undefined;
      return [
        {
          change:
            change === undefined
              ? null
              : changeWords(change === null ? null : changeLabel(write, change)),
          label: statistic.label.toLowerCase(),
          lead: index === 0,
          value:
            value === null
              ? NO_DATA
              : judgeFigure(
                  context.target,
                  judgeOf(values.series, id),
                  "window",
                  value,
                  write(value)
                ).text,
        },
      ];
    }),
    places: [],
    repositoryNote: repositoryNoteOf(values.via_repository),
    statistics: spec.statistics.map(({ id }) => id),
  };
}

/** What a box sizes a section's chart of `item` by, a day at a time (`dayChartModel`): each of
 *  `series` the eval holds; null where it holds none of them. */
export function sizedDayChart(
  answer: EvalRanges,
  item: EvalLayoutItem,
  head: { readonly name: string; readonly title: string },
  series: readonly ChartSeriesSpec[]
): SizedChart | null {
  const context = {
    compare: answer.compare,
    target: targetOf(item.verdict),
    window: answer.window,
  };
  const drawn = heldSeries(item.series, series);
  if (drawn.length === 0) return null;
  return {
    comparable: true,
    legend:
      answer.compare === null
        ? null
        : legendWords(
            answer.compare,
            drawn.every(({ spec, values }) => compareEmptyOf(values, spec, context))
          ),
    name: head.name,
    series: drawn.map(({ spec, values }) => sizedSeriesOf(values, spec, context)),
    title: head.title,
  };
}

/** What a box sizes a section's chart of `item` by, one bar a category (`categoryChartModel`):
 *  each bar's label and its value of `spec`'s first statistic, written as `CategoryBars` writes
 *  it, and the first category's notes; null where the eval holds none of the categories. */
export function sizedCategoryChart(
  answer: EvalRanges,
  item: EvalLayoutItem,
  head: { readonly name: string; readonly title: string },
  categories: readonly Category[],
  spec: SeriesSpec
): SizedChart | null {
  const drawn = categories.flatMap(({ label, name }) => {
    const values = item.series?.find((candidate) => candidate.series === name);
    return values === undefined ? [] : [{ label, values }];
  });
  const first = drawn[0]?.values;
  if (first === undefined) return null;
  const statistic = spec.statistics[0]?.id;
  const write = writerOf(first.unit, statistic ?? "");
  return {
    comparable: true,
    legend:
      answer.compare === null
        ? null
        : legendWords(
            answer.compare,
            drawn.every(
              ({ values }) =>
                values.compare_stated === null ||
                spec.statistics.every(({ id }) => (values.compare?.[id] ?? null) === null)
            )
          ),
    name: head.name,
    series: [
      {
        dataNote: dataNoteOf(first.data_since, answer.window),
        figures: [],
        places: drawn.map(({ label, values }) => {
          const value = statistic === undefined ? null : (values.window?.[statistic] ?? null);
          return { label, value: value === null ? NO_DATA : write(value)(0) };
        }),
        repositoryNote: repositoryNoteOf(first.via_repository),
        statistics: spec.statistics.map(({ id }) => id),
      },
    ],
    title: head.title,
  };
}
