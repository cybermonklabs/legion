import type { GradeNumbers, HourNumbers } from "@legion/contracts/dispatch-api-v2";

import { clockWords, dayWords } from "../activity-shell/activity-words";
import { type Band, bandsOf, type Split } from "./experiment-figures";
import { spanWords } from "./experiment-words";

export const HOUR_MS = 3_600_000;
export const QUIET_AFTER_MS = 6 * HOUR_MS;
export const FOLD_SHARE = 0.08;
export const FOLD_SHARE_NARROW = 0.14;

export interface ChartSpan {
  readonly first: string | null;
  readonly last: string | null;
  readonly now: string;
  readonly start: string;
}

export interface HourColumn {
  readonly at: string;
  readonly bands: Split<Band>;
  readonly hour: HourNumbers | null;
  readonly index: number;
}

export interface Fold {
  readonly words: string;
  readonly width: number;
}

export interface Tick {
  readonly label: string;
  readonly x: number;
}

export interface ChartLayout {
  readonly columns: readonly HourColumn[];
  readonly columnWidth: number;
  readonly fold: Fold | null;
  readonly newestEnd: number;
  readonly now: number;
  readonly ticks: readonly Tick[];
  readonly xOf: (at: number) => number;
}

function hourFloor(at: number): number {
  return Math.floor(at / HOUR_MS) * HOUR_MS;
}

const TICK_STEPS = [1, 2, 3, 6, 12, 24, 48] as const;

function tickStep(columns: number): number {
  return TICK_STEPS.find((step) => columns / step <= 12) ?? 48;
}

export function chartLayout(
  span: ChartSpan,
  hours: readonly HourNumbers[],
  narrow: boolean
): ChartLayout {
  const now = Date.parse(span.now);
  const start = hourFloor(Math.max(Date.parse(span.start), Date.parse(span.first ?? span.start)));
  const last = span.last === null ? null : Date.parse(span.last);
  const quiet = last !== null && now - last > QUIET_AFTER_MS;
  const newestEnd = quiet && last !== null ? hourFloor(last) + HOUR_MS : hourFloor(now) + HOUR_MS;
  const count = Math.max(1, Math.round((newestEnd - start) / HOUR_MS));
  const share = quiet ? (narrow ? FOLD_SHARE_NARROW : FOLD_SHARE) : 0;
  const fold = quiet && last !== null ? { width: share, words: spanWords(last, now) } : null;
  const columnWidth = (1 - share) / count;
  const byHour = new Map(hours.map((hour) => [Date.parse(hour.hour), hour]));
  const columns: HourColumn[] = [];
  for (let index = 0; index < count; index++) {
    const at = newestEnd - (index + 1) * HOUR_MS;
    const hour = byHour.get(at) ?? null;
    columns.push({ at: new Date(at).toISOString(), bands: bandsOf(hour?.states), hour, index });
  }
  const xOf = (at: number): number => {
    if (at >= newestEnd) {
      if (share === 0 || now <= newestEnd) return 0;
      return share * Math.max(0, Math.min(1, (now - at) / (now - newestEnd)));
    }
    return share + ((newestEnd - at) / HOUR_MS) * columnWidth;
  };
  const step = tickStep(count);
  const ticks: Tick[] = [];
  for (const column of columns) {
    const at = Date.parse(column.at);
    const date = new Date(at);
    if (date.getUTCHours() % step !== 0) continue;
    const label =
      date.getUTCHours() === 0
        ? dayWords(column.at)
        : `${String(date.getUTCHours()).padStart(2, "0")}:00`;
    ticks.push({ label, x: xOf(at) });
  }
  return { columnWidth, columns, fold, newestEnd, now, ticks, xOf };
}

export interface StepSegment {
  readonly from: number;
  readonly to: number;
  readonly value: number;
}

export interface StepLine {
  readonly readings: readonly { readonly at: string; readonly x: number; readonly value: number }[];
  readonly segments: readonly StepSegment[];
}

export function stepLine(
  layout: ChartLayout,
  grades: readonly GradeNumbers[],
  value: (grade: GradeNumbers) => number | null | undefined,
  total: number
): StepLine {
  const readings = grades
    .map((grade) => ({ at: grade.at, count: value(grade) }))
    .filter(
      (reading): reading is { at: string; count: number } => typeof reading.count === "number"
    )
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  const scale = total > 0 ? total : Math.max(1, ...readings.map((reading) => reading.count));
  const points = readings.map((reading) => ({
    at: reading.at,
    value: reading.count / scale,
    x: layout.xOf(Date.parse(reading.at)),
  }));
  const segments = points.map((point, index) => ({
    from: index === points.length - 1 ? 0 : (points[index + 1]?.x ?? 0),
    to: point.x,
    value: point.value,
  }));
  return { readings: points, segments };
}

export function columnTitle(column: HourColumn, parts: readonly string[]): string {
  return [clockWords(column.at), ...parts].join(" · ");
}
