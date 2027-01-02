import type { ChartWindow } from "./chart-model";
import { agoWords, utcClock, utcDay } from "./design-words";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

const FOLD_SHARE = 0.13;
const NARROW_FOLD_SHARE = 0.2;

const TICK_STEPS = [
  5 * MINUTE,
  10 * MINUTE,
  15 * MINUTE,
  30 * MINUTE,
  HOUR,
  2 * HOUR,
  3 * HOUR,
  6 * HOUR,
  12 * HOUR,
  DAY,
  2 * DAY,
  4 * DAY,
  7 * DAY,
] as const;

export interface ChartAxis {
  readonly amber: boolean;
  readonly first: number;
  readonly fold: boolean;
  readonly gap: number;
  readonly last: number;
  readonly now: number;
  readonly share: number;
  readonly x: (at: number) => number;
}

export interface ChartTick {
  readonly at: number;
  readonly label: string;
  readonly x: number;
}

export interface ChartTicks {
  readonly fold: string | null;
  readonly now: string;
  readonly ticks: readonly ChartTick[];
}

const NOW_PX = 26;
const LABEL_GAP_PX = 8;
const CHARACTER_PX = 7;
const SPACE_PX = 3.5;
const TICK_ROOM_PX = 70;

function textPx(words: string): number {
  let px = 0;
  for (const character of words) {
    px += character === " " || character === ":" ? SPACE_PX : CHARACTER_PX;
  }
  return px;
}

export function chartAxis(window: ChartWindow, narrow: boolean): ChartAxis {
  const { now } = window;
  const given = window.first < Math.min(window.last, now);
  const end = given ? Math.min(window.last, now) : now;
  const span = Math.max(given ? end - window.first : 8 * DAY, 20 * MINUTE);
  const pad = span * 0.03;
  const first = end - span - pad;
  const last = Math.min(now, end + pad * 0.6);
  const gap = now - last;
  const inner = last - first;
  const fold = gap > Math.max(0.35 * inner, 2 * HOUR);
  const share = fold ? (narrow ? NARROW_FOLD_SHARE : FOLD_SHARE) : gap / (now - first);
  const x = (at: number): number => {
    const seen = Math.min(now, at);
    if (seen >= last) return gap > 0 ? ((now - seen) / gap) * share : 0;
    return Math.min(1, share + ((last - seen) / inner) * (1 - share));
  };
  return { amber: window.amber, first, fold, gap, last, now, share, x };
}

function tickStep(inner: number, most: number): number {
  const step = TICK_STEPS.find((each) => inner / each <= most);
  return step ?? Math.ceil(inner / most / (7 * DAY)) * 7 * DAY;
}

function tickLabel(at: number, step: number, inner: number, newest: boolean): string {
  if (step >= DAY || at % DAY === 0) return utcDay(at);
  const day = newest && step >= HOUR && inner > 20 * HOUR ? `${utcDay(at)} ` : "";
  return `${day}${utcClock(at)}`;
}

function foldWords(
  axis: ChartAxis,
  narrow: boolean,
  stripPx: number | null,
  low: number,
  first: ChartTick | undefined
): string | null {
  if (!axis.fold) return null;
  const quiet = agoWords(axis.gap);
  const words = narrow ? [quiet] : [`${quiet} quiet`, quiet];
  if (stripPx === null) return words[0] ?? null;
  const tickEdge = first === undefined ? stripPx : first.x * stripPx - textPx(first.label) / 2;
  const room = Math.min(low * stripPx, tickEdge - LABEL_GAP_PX) - NOW_PX - LABEL_GAP_PX;
  return words.find((each) => textPx(each) <= room) ?? null;
}

export function chartTicks(
  axis: ChartAxis,
  narrow: boolean,
  stripPx: number | null = null
): ChartTicks {
  const inner = axis.last - axis.first;
  const most = narrow ? 3 : 7;
  const room = stripPx === null ? most : Math.floor(stripPx / TICK_ROOM_PX);
  const step = tickStep(inner, Math.max(2, Math.min(most, room)));
  const low = axis.fold ? axis.share + (narrow ? 0.1 : 0.04) : narrow ? 0.2 : 0.06;
  const high = narrow ? 0.9 : 0.96;
  const ticks: ChartTick[] = [];
  for (let at = Math.floor(axis.last / step) * step; at > axis.first; at -= step) {
    const x = axis.x(at);
    if (x < low || x > high) continue;
    const label = tickLabel(at, step, inner, ticks.length === 0);
    if (stripPx !== null) {
      const half = textPx(label) / 2;
      if (x * stripPx - half < NOW_PX + LABEL_GAP_PX || x * stripPx + half > stripPx) continue;
    }
    ticks.push({ at, label, x });
  }
  return { fold: foldWords(axis, narrow, stripPx, low, ticks[0]), now: "now", ticks };
}
