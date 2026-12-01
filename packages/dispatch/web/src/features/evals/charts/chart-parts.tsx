// The parts several declared charts' renderers draw alike (dispatch://INFRA-2918/artifact/
// plan-md, D10): the line over a mock-up that says whose it is, its hatched MOCK-UP over an SVG
// plot or an HTML chart, the key of a chart's colours, the line in a plot's place where it has no
// reading, the lines under it, and an edge's arrowhead; with the tick step of a value axis, its
// ticks, a log scale and the cut of a long name.
import type { ReactNode } from "react";

import { chartPlot } from "../../../theme/classes";
import { textMutedOnSurface, textSecondaryOnCanvas } from "../../../theme/shell-classes";
import { highestOf, lowestOf } from "../chart-model";

/** The step of about `count` ticks over `span`: 1, 2, 2.5 or 5 times a power of ten, a whole
 *  number where the axis ticks whole numbers only. */
export function niceStep(span: number, count: number, whole: boolean): number {
  const raw = span / count;
  if (!(raw > 0)) return 1;
  const power = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((times) => times * power).find((one) => one >= raw) ?? raw;
  return whole ? Math.max(1, Math.ceil(step)) : step;
}

/** The ticks `step` apart from the first at or past `from` to `to` (and a rounding error past it),
 *  each rounded to 12 significant digits. */
export function stepTicks(from: number, to: number, step: number): number[] {
  const ticks: number[] = [];
  for (let tick = Math.ceil(from / step) * step; tick <= to + step * 1e-9; tick += step) {
    ticks.push(Number(tick.toPrecision(12)));
  }
  return ticks;
}

/** An axis's scale: where a value stands on it, its ticks, its ends, and whether it is a log
 *  scale. */
export interface Scale {
  readonly at: (value: number) => number;
  readonly ticks: readonly number[];
  readonly low: number;
  readonly high: number;
  readonly log: boolean;
}

/** A log scale over the positive `values`: its ends at powers of ten, which it ticks, with 2 and 5
 *  times them where powers of ten alone give fewer than three ticks, and its low end where its
 *  range holds no power of ten. */
export function logScale(
  values: readonly number[],
  ends: { readonly min: number | null; readonly max: number | null },
  range: readonly [number, number]
): Scale {
  const positive = values.filter((value) => value > 0);
  const lowest = positive.length === 0 ? 1 : lowestOf(positive);
  const highest = positive.length === 0 ? 10 : highestOf(positive);
  const low = ends.min ?? 10 ** Math.floor(Math.log10(lowest));
  const high = ends.max ?? 10 ** Math.ceil(Math.log10(highest));
  const top = high > low ? high : low * 10;
  const ticks: number[] = [];
  for (let power = Math.ceil(Math.log10(low)); 10 ** power <= top * (1 + 1e-9); power++) {
    ticks.push(10 ** power);
  }
  const all =
    ticks.length >= 3
      ? ticks
      : ticks
          .flatMap((tick) => [tick, tick * 2, tick * 5])
          .concat(ticks.length === 0 ? [low] : [])
          .filter((tick) => tick >= low && tick <= top);
  const span = Math.log10(top) - Math.log10(low) || 1;
  return {
    at: (value) =>
      range[0] +
      ((Math.log10(Math.max(value, low / 1e6)) - Math.log10(low)) / span) * (range[1] - range[0]),
    high: top,
    log: true,
    low,
    ticks: all,
  };
}

/** `text`, cut to `chars` characters with an ellipsis where it is longer. */
export function cut(text: string, chars: number): string {
  return text.length > chars ? `${text.slice(0, chars - 1)}\u2026` : text;
}

/** The line over a chart that says it draws its owner's mock-up, where it draws one. */
export function MockupLine({ line }: { line: string | null }): ReactNode {
  if (line === null) return null;
  return (
    <p className={`text-xs font-medium ${textMutedOnSurface}`} data-mockup-line>
      {line}
    </p>
  );
}

/** The hatching a mock-up's plot is drawn under, for `MockupCover` to fill with. */
export function Hatch({ id }: { id: string }): ReactNode {
  return (
    <pattern
      height={8}
      id={id}
      patternTransform="rotate(45)"
      patternUnits="userSpaceOnUse"
      width={8}
    >
      <line className={chartPlot.mockup} strokeWidth={2} x1={0} x2={0} y1={0} y2={8} />
    </pattern>
  );
}

/** The hatching over a mock-up's plot, and its word. */
export function MockupCover(props: {
  hatchId: string;
  left: number;
  right: number;
  top: number;
  bottom: number;
}): ReactNode {
  const { bottom, left, right, top } = props;
  return (
    <g data-mockup>
      <rect
        fill={`url(#${props.hatchId})`}
        height={bottom - top}
        opacity={0.5}
        width={right - left}
        x={left}
        y={top}
      />
      <text
        className={chartPlot.text}
        fontSize={14}
        fontWeight={600}
        opacity={0.6}
        textAnchor="middle"
        x={(left + right) / 2}
        y={(top + bottom) / 2}
      >
        MOCK-UP
      </text>
    </g>
  );
}

/** The word MOCK-UP across a chart drawn in HTML, over the box it is the last child of. */
export function MockupStamp(): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`pointer-events-none absolute inset-0 flex items-center justify-center text-sm font-semibold opacity-60 ${textMutedOnSurface}`}
      data-mockup
    >
      MOCK-UP
    </span>
  );
}

/** A chart's key: its entries, in a row that wraps. */
export function KeyList({ children }: { children: ReactNode }): ReactNode {
  return (
    <ul
      aria-label="Key"
      className={`flex flex-wrap gap-x-3 gap-y-0.5 text-xs ${textSecondaryOnCanvas}`}
    >
      {children}
    </ul>
  );
}

/** An entry of a chart's key (`data-key`, its name): a dot of its colour (`swatch`, its classes),
 *  and its words. */
export function KeyDot(props: { children: ReactNode; name: string; swatch: string }): ReactNode {
  return (
    <li className="flex items-center gap-1" data-key={props.name}>
      <span aria-hidden="true" className={`inline-block h-2 w-2 rounded-full ${props.swatch}`} />
      {props.children}
    </li>
  );
}

/** What stands in a chart's plot where neither range holds a reading of its series. */
export function PlotEmpty(): ReactNode {
  return (
    <p className={`text-xs ${textMutedOnSurface}`} data-plot-empty>
      No reading of this chart's series in the window.
    </p>
  );
}

/** The lines under a chart's plot, where it has any. */
export function PlotNotes({ notes }: { notes: readonly string[] }): ReactNode {
  if (notes.length === 0) return null;
  return (
    <div className={`flex flex-col text-[11px] ${textMutedOnSurface}`} data-plot-notes>
      {notes.map((note) => (
        <p key={note}>{note}</p>
      ))}
    </div>
  );
}

/** The arrowhead an edge of a graph ends in, painted with `paint`'s classes. */
export function ArrowMarker({ id, paint }: { id: string; paint: string }): ReactNode {
  return (
    <marker
      id={id}
      markerHeight={7}
      markerWidth={7}
      orient="auto"
      refX={8}
      refY={4}
      viewBox="0 0 8 8"
    >
      <path className={paint} d="M0,0 L8,4 L0,8 Z" />
    </marker>
  );
}

/** What an edge's hover text says: its two ends, and its words where it has any. */
export function edgeTip(from: string, to: string, label: string): string {
  return `${from} \u2192 ${to}${label === "" ? "" : `: ${label}`}`;
}
