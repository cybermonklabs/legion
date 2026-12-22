import {
  type CSSProperties,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  TableBody,
  TableCell,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../../components/TableShell";
import { answerChart, textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, card, textMutedOnSurface } from "../../../theme/shell-classes";
import { issueStatuses } from "../../project/board-model";
import { type BlockOf, cellNumber, columnText, columnWords } from "./block-cells";

/** One point of a chart: its place along the axis in Dispatch's words, and its value. */
export interface ChartPoint {
  readonly label: string;
  readonly value: number;
}

/** Where a status's column stands on the board (`issueStatuses`, the board's columns in their
 *  order); a status the board has no column for stands after them all. */
function boardPlace(status: unknown): number {
  const place =
    typeof status === "string" ? (issueStatuses as readonly string[]).indexOf(status) : -1;
  return place === -1 ? issueStatuses.length : place;
}

/** The points of a chart's block: one for each row with a number in the spec's `y`, its `x` in
 *  Dispatch's words ("In progress", "P1"), as `columnText` writes a table's cell. A chart along
 *  the status puts its places in the order the board puts its columns, whatever order the read
 *  answered its groups in; along any other field, in the read's order. */
export function chartPoints(block: BlockOf<"chart">): readonly ChartPoint[] {
  const { x, y } = block.spec;
  const rows =
    x === "status"
      ? [...block.rows].sort((one, other) => boardPlace(one[x]) - boardPlace(other[x]))
      : block.rows;
  return rows.flatMap((row) => {
    const value = cellNumber(row[y]);
    return value === undefined ? [] : [{ label: columnText(x, row[x]), value }];
  });
}

/** The height, in pixels, of the drawing of the bars or the line with the value axis beside it;
 *  the category axis's labels stand in a row of their own under it. */
const PLOT_HEIGHT = 160;

/** The room, in pixels, above the value axis's top tick: the value written over the tallest bar
 *  or point stands in it. */
const TOP_ROOM = 20;

/** The room, in pixels, under the value axis's lowest tick, which holds the lower half of that
 *  tick's label. */
const BOTTOM_ROOM = 8;

/** The room, in pixels, right of the last place. */
const RIGHT_ROOM = 16;

/** The gap, in pixels, on each side of a tick label: from the chart's left edge, and from the
 *  plot. */
const TICK_GAP = 8;

/** The width, in pixels, a tick label is given for each of its characters: the widest digit of the
 *  12 px faces the app draws in. */
const TICK_CHARACTER = 8;

/** The width, in pixels, a category label is given for each character of a word where the page
 *  has no canvas to measure the word on: a letter of the app's 12 px faces, rounded up. */
const LABEL_CHARACTER = 7;

/** The size, in rem, of the face the category labels are drawn in: their row's `text-xs`. */
const LABEL_SIZE = 0.75;

/** How many steps the value axis aims for between its lowest tick and its highest. */
const TICK_STEPS = 4;

/** The share of its place a bar takes, and the widest a bar grows, in pixels. */
const BAR_SHARE = 0.6;
const BAR_MAX = 48;

/** The radius, in pixels, of a point of a line. */
const POINT_RADIUS = 4;

/** The padding, in pixels, on each side of a level label (`px-1`). The labels sit level under
 *  their places, each wrapped at its words to its place's width, only where a level place holds
 *  the widest word of every label inside that padding. Otherwise they all slant: a level label
 *  wrapped to a place narrower than one of its words breaks inside that word ("In progres" over
 *  "s"), and a word broken into a letter or two a line reads as nothing. */
const LEVEL_LABEL_PADDING = 4;

/** How long a slanted label runs, in pixels, before it is cut with an ellipsis. */
const SLANTED_LABEL_MAX = 96;

/** How far, in pixels, a slanted label at its longest reaches across and down: it runs at 45
 *  degrees from its place. The row of slanted labels is that tall, with room for a line of text,
 *  and the plot starts at least that far in, so the first label stays inside the chart. */
const SLANTED_REACH = Math.ceil(SLANTED_LABEL_MAX * Math.SQRT1_2);
const SLANTED_ROW = SLANTED_REACH + 16;

/** The gap, in pixels, between a bar or a point and the tip that shows its value. */
const TIP_GAP = 6;

/**
 * The ticks of a value axis that starts at 0 and holds every one of `values`, the lowest first:
 * whole multiples of one step of 1, 2 or 5 times a power of ten, about `TICK_STEPS` of them, and
 * a step of at least 1 where every value is a whole number, as a count is. A negative value takes
 * the axis below 0; with no value or only zeros, the axis runs from 0 to one step.
 */
function valueTicks(values: readonly number[]): readonly number[] {
  const low = Math.min(0, ...values);
  const high = Math.max(0, ...values);
  const rough = (high - low || 1) / TICK_STEPS;
  const power = 10 ** Math.floor(Math.log10(rough));
  const nice = [1, 2, 5].map((factor) => factor * power).find((step) => step >= rough);
  const step = Math.max(nice ?? 10 * power, values.every(Number.isInteger) ? 1 : 0);
  const first = Math.floor(low / step);
  const last = Math.max(Math.ceil(high / step), first + 1);
  // Each tick is rounded to 12 significant digits, so a step of 0.1 writes 0.3, not
  // 0.30000000000000004.
  return Array.from({ length: last - first + 1 }, (_, index) =>
    Number(((first + index) * step).toPrecision(12))
  );
}

/** Where a chart `width` pixels wide draws its points. */
interface ChartLayout {
  /** The x of the value axis: the plot runs from it to `RIGHT_ROOM` short of the right edge. */
  readonly left: number;
  /** The width of each point's place along the category axis. */
  readonly place: number;
  /** Whether a level place is narrower than the widest word of a label, so the category labels
   *  slant. */
  readonly slanted: boolean;
  /** The value axis's ticks, the lowest first. */
  readonly ticks: readonly number[];
  /** The y of a value on the value axis, down from the top of the drawing. */
  readonly y: (value: number) => number;
}

/** How `points` are laid out across a chart `width` pixels wide: the value axis's ticks and the
 *  room their labels take at the left, each place's share of what is left, and whether the
 *  category labels slant, where `widestWord` is the width, in pixels, of the widest word of all
 *  the points' labels in the labels' face. */
function chartLayout(
  points: readonly ChartPoint[],
  width: number,
  widestWord: number
): ChartLayout {
  const ticks = valueTicks(points.map((point) => point.value));
  const widest = Math.max(...ticks.map((tick) => String(tick).length));
  const axisRoom = TICK_GAP + widest * TICK_CHARACTER + TICK_GAP;
  const count = Math.max(points.length, 1);
  const levelPlace = (width - axisRoom - RIGHT_ROOM) / count;
  const slanted = levelPlace - 2 * LEVEL_LABEL_PADDING < widestWord;
  const left = slanted ? Math.max(axisRoom, SLANTED_REACH + TICK_GAP) : axisRoom;
  const place = Math.max(width - left - RIGHT_ROOM, 0) / count;
  const bottom = ticks[0] ?? 0;
  const top = ticks.at(-1) ?? 1;
  const span = PLOT_HEIGHT - TOP_ROOM - BOTTOM_ROOM;
  return {
    left,
    place,
    slanted,
    ticks,
    y: (value) => TOP_ROOM + ((top - value) / (top - bottom)) * span,
  };
}

/** Where the tip of a point stands in a chart `width` wide: beside its bar or point, whose centre
 *  is at `centre` and whose edge `reach` from it, on the side with more room, and no wider than
 *  the room on that side. */
function tipPlace(centre: number, reach: number, width: number): CSSProperties {
  if (centre <= width / 2) {
    const left = centre + reach + TIP_GAP;
    return { left, maxWidth: width - left - TIP_GAP };
  }
  const right = width - (centre - reach - TIP_GAP);
  return { maxWidth: width - right - TIP_GAP, right };
}

/** How wide a category label's `text` is drawn, in pixels. */
type LabelWidth = (text: string) => number;

/**
 * How wide the chart in `host` draws a category label's words: measured on a canvas, which lays
 * out nothing on the page, in the labels' face, `LABEL_SIZE` rem of the root's font size in the
 * host's `font-family`; `LABEL_CHARACTER` a character where the page has no canvas. The chart
 * makes its canvas once, and sets the canvas's font, which parses it, only when the font changes.
 *
 * The face is read as the chart is first laid out, and again on each `loadingdone` of the
 * document's fonts: a face the document was loading has arrived, or failed, so the same family
 * now draws other widths, and each reading gives a new function, so the labels' words are
 * measured again in the face that now draws them.
 */
function useLabelWidth(host: RefObject<HTMLElement | null>): LabelWidth {
  const [labelWidth, setLabelWidth] = useState<LabelWidth>(
    () => (text: string) => text.length * LABEL_CHARACTER
  );
  useLayoutEffect(() => {
    const element = host.current;
    if (element === null) {
      return;
    }
    const context = document.createElement("canvas").getContext("2d");
    if (context === null) {
      return;
    }
    let set = "";
    const read = () => {
      const rem = Number.parseFloat(window.getComputedStyle(document.documentElement).fontSize);
      const font = `${LABEL_SIZE * rem}px ${window.getComputedStyle(element).fontFamily}`;
      if (font !== set) {
        context.font = font;
        set = font;
      }
      setLabelWidth(() => (text: string) => context.measureText(text).width);
    };
    read();
    const fonts = "fonts" in document ? document.fonts : undefined;
    fonts?.addEventListener("loadingdone", read);
    return () => fonts?.removeEventListener("loadingdone", read);
  }, [host]);
  return labelWidth;
}

/**
 * A chart: one series, the spec's `x` along a category axis and its `y` on a value axis from 0, as
 * bars or a line, drawn as SVG at the width its box has and drawn again as that width changes
 * (a `ResizeObserver`). Each place is labelled in Dispatch's words under the axis: level and
 * wrapped at its words where a place holds the widest word of every label, slanted and cut with
 * an ellipsis where it does not. Each bar or point has its value written above it, and shows its
 * place and its value in a tip while the pointer is over its place or it has the focus.
 *
 * The drawing is named by the chart's caption, and is one stop of the tab order however many
 * points it has: the focus enters on one point, and the arrow keys, Home and End move it along
 * the points in the axis's order, each named by its place and its value, so a keyboard reaches
 * every value without a stop per point. Every point is a row the server's read returned, and the
 * same rows are written out under the chart as a table a screen reader reads. Nothing of the chart
 * is stored: it is drawn from the answer's own block frame, and drawn again from the same frame
 * when the run is replayed.
 */
export function ChartBlock({ block }: { readonly block: BlockOf<"chart"> }): ReactNode {
  const host = useRef<HTMLDivElement>(null);
  const marks = useRef<(SVGGElement | null)[]>([]);
  const [width, setWidth] = useState(0);
  // The point the chart's one tab stop is on, the point the pointer is over and the point that
  // has the focus.
  const [stop, setStop] = useState(0);
  const [pointed, setPointed] = useState<number | null>(null);
  const [focused, setFocused] = useState<number | null>(null);
  const { mark, x, y } = block.spec;
  const points = useMemo(() => chartPoints(block), [block]);
  const labelWidth = useLabelWidth(host);
  // The widest word of all the labels: a level label wraps at whitespace.
  const widestWord = useMemo(
    () =>
      Math.max(
        0,
        ...points.flatMap((point) => point.label.split(/\s+/)).map((word) => labelWidth(word))
      ),
    [points, labelWidth]
  );
  const xWords = columnWords(x);
  const yWords = columnWords(y);
  // What the chart counts: the chart and the table under it are named by it.
  const caption = block.title === "" ? `${yWords} by ${xWords}` : block.title;

  // The width is read before the browser paints, so the first frame already holds the chart.
  useLayoutEffect(() => {
    const element = host.current;
    if (element === null) {
      return;
    }
    const measure = () => setWidth(element.clientWidth);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  const layout = width > 0 ? chartLayout(points, width, widestWord) : undefined;
  const tabStop = Math.min(stop, points.length - 1);
  const shown = pointed ?? focused;

  const onKeyDown = (event: KeyboardEvent<SVGGElement>, index: number) => {
    const next =
      event.key === "ArrowRight"
        ? index + 1
        : event.key === "ArrowLeft"
          ? index - 1
          : event.key === "Home"
            ? 0
            : event.key === "End"
              ? points.length - 1
              : undefined;
    if (next === undefined) {
      return;
    }
    event.preventDefault();
    // The point's focus handler moves the tab stop to it.
    marks.current[Math.max(0, Math.min(points.length - 1, next))]?.focus();
  };

  const drawing = (() => {
    if (layout === undefined) {
      return null;
    }
    const { left, place, slanted, ticks } = layout;
    const plotRight = width - RIGHT_ROOM;
    const zero = layout.y(0);
    const barWidth = Math.min(place * BAR_SHARE, BAR_MAX);
    const reach = mark === "bar" ? barWidth / 2 : POINT_RADIUS;
    const centre = (index: number) => left + place * (index + 0.5);
    const tipPoint = shown === null ? undefined : points[shown];
    return (
      <>
        {/* The drawing is named by the chart's caption. What only draws the scale (the band
            behind the place whose tip shows, the grid, the ticks, the line and the axis) is in
            two layers a screen reader skips; each point is named by its place and its value. */}
        <svg
          aria-label={caption}
          aria-roledescription={mark === "bar" ? "bar chart" : "line chart"}
          className="block w-full overflow-visible text-xs"
          height={PLOT_HEIGHT}
          viewBox={`0 0 ${width} ${PLOT_HEIGHT}`}
        >
          <svg aria-hidden="true" overflow="visible">
            {shown === null ? null : (
              <rect
                className={answerChart.band}
                height={PLOT_HEIGHT - TOP_ROOM - BOTTOM_ROOM}
                width={place}
                x={left + place * shown}
                y={TOP_ROOM}
              />
            )}
            {ticks.map((tick) => (
              <g key={tick}>
                <line
                  className={answerChart.grid}
                  x1={left}
                  x2={plotRight}
                  y1={layout.y(tick)}
                  y2={layout.y(tick)}
                />
                <text
                  className={answerChart.label}
                  data-testid="going-block-chart-tick"
                  dominantBaseline="middle"
                  textAnchor="end"
                  x={left - TICK_GAP}
                  y={layout.y(tick)}
                >
                  {String(tick)}
                </text>
              </g>
            ))}
            {mark === "line" ? (
              <polyline
                className={answerChart.line}
                data-testid="going-block-chart-line"
                fill="none"
                points={points
                  .map((point, index) => `${centre(index)},${layout.y(point.value)}`)
                  .join(" ")}
                strokeLinejoin="round"
                strokeWidth={2}
              />
            ) : null}
          </svg>
          {points.map((point, index) => {
            const at = centre(index);
            const end = layout.y(point.value);
            // A bar runs from the axis's 0 to its value, and its value is written past its end:
            // above a bar that rises, below one that falls; above every point of a line.
            const valueAt =
              mark === "bar" && point.value < 0 ? end + 12 : end - (mark === "bar" ? 4 : 8);
            return (
              // biome-ignore lint/a11y/noInteractiveElementToNoninteractiveRole: a point is a picture of one value with no action; it takes the focus only so a keyboard reaches its tip, and a screen reader its name.
              <g
                aria-label={`${point.label}, ${yWords}: ${point.value}`}
                className="outline-none"
                data-testid="going-block-chart-mark"
                key={index}
                onBlur={() => setFocused((was) => (was === index ? null : was))}
                onFocus={() => {
                  setStop(index);
                  setFocused(index);
                }}
                onKeyDown={(event) => onKeyDown(event, index)}
                onPointerEnter={() => setPointed(index)}
                onPointerLeave={() => setPointed((was) => (was === index ? null : was))}
                ref={(element) => {
                  marks.current[index] = element;
                }}
                role="img"
                tabIndex={index === tabStop ? 0 : -1}
              >
                {/* The whole of the place is where the pointer shows the tip, however short its
                    bar. */}
                <rect
                  fill="transparent"
                  height={PLOT_HEIGHT - TOP_ROOM - BOTTOM_ROOM}
                  width={place}
                  x={left + place * index}
                  y={TOP_ROOM}
                />
                {mark === "bar" ? (
                  <rect
                    className={answerChart.bar}
                    height={Math.abs(zero - end)}
                    width={barWidth}
                    x={at - barWidth / 2}
                    y={Math.min(zero, end)}
                  />
                ) : (
                  <circle className={answerChart.point} cx={at} cy={end} r={POINT_RADIUS} />
                )}
                {focused === index ? (
                  <rect
                    className={answerChart.ring}
                    fill="none"
                    height={(mark === "bar" ? Math.abs(zero - end) : 2 * POINT_RADIUS) + 4}
                    rx={2}
                    strokeWidth={2}
                    width={2 * reach + 4}
                    x={at - reach - 2}
                    y={(mark === "bar" ? Math.min(zero, end) : end - POINT_RADIUS) - 2}
                  />
                ) : null}
                <text className={answerChart.label} textAnchor="middle" x={at} y={valueAt}>
                  {String(point.value)}
                </text>
              </g>
            );
          })}
          <svg aria-hidden="true" overflow="visible">
            <line className={answerChart.axis} x1={left} x2={plotRight} y1={zero} y2={zero} />
          </svg>
        </svg>
        {/* Each place's label, under its place: the points' own names carry them for a screen
            reader. */}
        <div
          aria-hidden="true"
          className={`grid text-xs ${textMutedOnSurface}`}
          data-labels={slanted ? "slanted" : "level"}
          data-testid="going-block-chart-labels"
          style={{
            gridTemplateColumns: `repeat(${Math.max(points.length, 1)}, minmax(0, 1fr))`,
            height: slanted ? SLANTED_ROW : undefined,
            marginLeft: left,
            marginRight: RIGHT_ROOM,
          }}
        >
          {points.map((point, index) =>
            slanted ? (
              <span className="relative" key={index}>
                {/* Its end at its place, running down to the left at 45 degrees. */}
                <span
                  className="absolute top-1 right-1/2 block origin-top-right -rotate-45 truncate"
                  style={{ maxWidth: SLANTED_LABEL_MAX }}
                  title={point.label}
                >
                  {point.label}
                </span>
              </span>
            ) : (
              <span className="break-words px-1 pt-1 pb-2 text-center" key={index}>
                {point.label}
              </span>
            )
          )}
        </div>
        {tipPoint === undefined || shown === null ? null : (
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute top-1 z-10 rounded border px-2 py-1 text-xs break-words ${card}`}
            data-testid="going-block-chart-tip"
            style={tipPlace(centre(shown), reach, width)}
          >
            <div className={`font-medium ${textPrimaryOnSurface}`}>{tipPoint.label}</div>
            <div className={textMutedOnSurface}>{`${yWords}: ${tipPoint.value}`}</div>
          </div>
        )}
      </>
    );
  })();

  return (
    <div>
      <div
        className={`relative w-full rounded border ${borderDefault}`}
        data-chart-drawn={layout === undefined ? "false" : "true"}
        data-testid="going-block-chart"
        ref={host}
      >
        {drawing}
      </div>
      {/* The chart's points for a reader who cannot see it, in the shared table, out of sight. */}
      <div className="sr-only" data-testid="going-block-chart-data">
        <TableShell label={caption} size="dense">
          <caption>{caption}</caption>
          <TableHead>
            <TableHeadCell>{xWords}</TableHeadCell>
            <TableHeadCell>{yWords}</TableHeadCell>
          </TableHead>
          <TableBody>
            {points.map((point, index) => (
              <TableRow data-testid="going-block-chart-point" key={index}>
                <TableCell>{point.label}</TableCell>
                <TableCell>{point.value}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </TableShell>
      </div>
    </div>
  );
}
