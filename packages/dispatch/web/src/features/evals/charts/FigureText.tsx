// One figure that a declared chart prints, named as the chart's table names it (`data-chart`,
// `data-series`, `data-statistic`, `data-x`, `data-range`, `data-value`), and the compare range's
// value beside it with the change from it (dispatch://INFRA-2918/artifact/plan-md, D10: number
// and text print each value's compare value and change beside it).
import type { ReactNode } from "react";

import { textMutedOnSurface } from "../../../theme/shell-classes";
import type { ChartModel, ChartPoint, ChartValue } from "../chart-model";

/** Which of a point's figures: its own, the compare range's, or the change between them. */
export type FigureRange = "window" | "compare" | "change";

/** Where a figure stands: its chart, its series in the model and its point. */
export interface FigurePlace {
  readonly chart: string;
  readonly series: string;
  readonly point: ChartPoint;
}

/** Where `point` of `model`'s first series stands, as its figures name it. */
export function placeOf(model: ChartModel, point: ChartPoint): FigurePlace {
  return { chart: model.name, point, series: model.series[0]?.name ?? "" };
}

/** The point's figure of `statistic` in `range`; undefined where the point has none. */
export function figureOf(
  point: ChartPoint,
  range: FigureRange,
  statistic: string
): ChartValue | undefined {
  const figures =
    range === "window" ? point.values : range === "compare" ? point.compare : point.change;
  return figures?.[statistic];
}

/** The point's figure of `statistic` in `range`; nothing where the point has none. */
export function FigureText(props: {
  className?: string;
  place: FigurePlace;
  range: FigureRange;
  statistic: string;
}): ReactNode {
  const { point } = props.place;
  const { range } = props;
  const value = figureOf(point, range, props.statistic);
  if (value === undefined) return null;
  return (
    <span
      className={`${value.state === "absent" ? textMutedOnSurface : ""} ${props.className ?? ""}`}
      data-chart={props.place.chart}
      data-range={range}
      data-series={props.place.series}
      data-statistic={props.statistic}
      data-value={value.value === null ? undefined : String(value.value)}
      data-x={point.x}
    >
      {value.label}
    </span>
  );
}

/** The point's figure of `statistic` in `range` as a span of an SVG text, after `prefix`; nothing
 *  where the point has none. */
export function FigureTspan(props: {
  place: FigurePlace;
  prefix?: string;
  range: FigureRange;
  statistic: string;
}): ReactNode {
  const { point } = props.place;
  const value = figureOf(point, props.range, props.statistic);
  if (value === undefined) return null;
  return (
    <tspan
      data-chart={props.place.chart}
      data-range={props.range}
      data-series={props.place.series}
      data-statistic={props.statistic}
      data-value={value.value === null ? undefined : String(value.value)}
      data-x={point.x}
    >
      {`${props.prefix ?? ""}${value.label}`}
    </tspan>
  );
}

/** While the compare range is shown, "vs" its value of `statistic`, and the change from it where
 *  both have one. */
export function ComparedText(props: {
  compare: boolean;
  place: FigurePlace;
  statistic: string;
}): ReactNode {
  const { place, statistic } = props;
  const { point } = place;
  if (!props.compare || point.compare === null || point.compare[statistic] === undefined) {
    return null;
  }
  const change = point.change?.[statistic];
  return (
    <span className={`text-xs ${textMutedOnSurface}`} data-compared={point.x}>
      {"vs "}
      <FigureText place={place} range="compare" statistic={statistic} />
      {change === undefined || change.value === null ? null : (
        <>
          {" ("}
          <FigureText place={place} range="change" statistic={statistic} />
          {")"}
        </>
      )}
    </span>
  );
}
