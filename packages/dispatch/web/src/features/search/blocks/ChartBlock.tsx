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
import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { answerChart, textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, card, textMutedOnSurface } from "../../../theme/shell-classes";
import { issueStatuses } from "../../project/board-model";
import { type BlockOf, cellNumber, columnText, columnWords } from "./block-cells";

export interface ChartPoint {
  readonly label: string;
  readonly value: number;
}

function boardPlace(status: unknown): number {
  const place =
    typeof status === "string" ? (issueStatuses as readonly string[]).indexOf(status) : -1;
  return place === -1 ? issueStatuses.length : place;
}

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

const PLOT_HEIGHT = 160;

const TOP_ROOM = 20;

const BOTTOM_ROOM = 8;

const RIGHT_ROOM = 16;

const TICK_GAP = 8;

const TICK_CHARACTER = 8;

const LABEL_CHARACTER = 7;

const LABEL_SIZE = 0.75;

const TICK_STEPS = 4;

const BAR_SHARE = 0.6;
const BAR_MAX = 48;

const POINT_RADIUS = 4;

const LEVEL_LABEL_PADDING = 4;

const SLANTED_LABEL_MAX = 96;

const SLANTED_REACH = Math.ceil(SLANTED_LABEL_MAX * Math.SQRT1_2);
const SLANTED_ROW = SLANTED_REACH + 16;

const TIP_GAP = 6;

function valueTicks(values: readonly number[]): readonly number[] {
  const low = Math.min(0, ...values);
  const high = Math.max(0, ...values);
  const rough = (high - low || 1) / TICK_STEPS;
  const power = 10 ** Math.floor(Math.log10(rough));
  const nice = [1, 2, 5].map((factor) => factor * power).find((step) => step >= rough);
  const step = Math.max(nice ?? 10 * power, values.every(Number.isInteger) ? 1 : 0);
  const first = Math.floor(low / step);
  const last = Math.max(Math.ceil(high / step), first + 1);
  return Array.from({ length: last - first + 1 }, (_, index) =>
    Number(((first + index) * step).toPrecision(12))
  );
}

interface ChartLayout {
  readonly left: number;
  readonly place: number;
  readonly slanted: boolean;
  readonly ticks: readonly number[];
  readonly y: (value: number) => number;
}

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

function tipPlace(centre: number, reach: number, width: number): CSSProperties {
  if (centre <= width / 2) {
    const left = centre + reach + TIP_GAP;
    return { left, maxWidth: width - left - TIP_GAP };
  }
  const right = width - (centre - reach - TIP_GAP);
  return { maxWidth: width - right - TIP_GAP, right };
}

type LabelWidth = (text: string) => number;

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

export function ChartBlock({ block }: { readonly block: BlockOf<"chart"> }): ReactNode {
  const host = useRef<HTMLDivElement>(null);
  const marks = useRef<(SVGGElement | null)[]>([]);
  const [width, setWidth] = useState(0);
  const [stop, setStop] = useState(0);
  const [pointed, setPointed] = useState<number | null>(null);
  const [focused, setFocused] = useState<number | null>(null);
  const { mark, x, y } = block.spec;
  const points = useMemo(() => chartPoints(block), [block]);
  const pointKeys = useMemo(() => occurrenceKeys(points, (point) => point.label), [points]);
  const labelWidth = useLabelWidth(host);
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
  const caption = block.title === "" ? `${yWords} by ${xWords}` : block.title;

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
        {}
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
            const valueAt =
              mark === "bar" && point.value < 0 ? end + 12 : end - (mark === "bar" ? 4 : 8);
            return (
              // biome-ignore lint/a11y/noInteractiveElementToNoninteractiveRole: a point is a picture of one value with no action; it takes the focus only so a keyboard reaches its tip, and a screen reader its name.
              <g
                aria-label={`${point.label}, ${yWords}: ${point.value}`}
                className="outline-none"
                data-testid="going-block-chart-mark"
                // biome-ignore lint/suspicious/noArrayIndexKey: a mark is its place on the axis: the focus, the pointer, the tab stop and the refs are all kept by place, so its key is its place too.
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
                {}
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
        {}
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
              <span className="relative" key={pointKeys[index]}>
                {}
                <span
                  className="absolute top-1 right-1/2 block origin-top-right -rotate-45 truncate"
                  style={{ maxWidth: SLANTED_LABEL_MAX }}
                  title={point.label}
                >
                  {point.label}
                </span>
              </span>
            ) : (
              <span className="break-words px-1 pt-1 pb-2 text-center" key={pointKeys[index]}>
                {point.label}
              </span>
            )
          )}
        </div>
        {tipPoint === undefined || shown === null ? null : (
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute top-1 rounded-md border px-2 py-1 text-xs break-words ${card}`}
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
        className={`relative w-full rounded-lg border ${borderDefault}`}
        data-chart-drawn={layout === undefined ? "false" : "true"}
        data-testid="going-block-chart"
        ref={host}
      >
        {drawing}
      </div>
      {}
      <div className="sr-only" data-testid="going-block-chart-data">
        <TableShell label={caption} size="dense">
          <caption>{caption}</caption>
          <TableHead>
            <TableHeadCell>{xWords}</TableHeadCell>
            <TableHeadCell>{yWords}</TableHeadCell>
          </TableHead>
          <TableBody>
            {points.map((point, index) => (
              <TableRow data-testid="going-block-chart-point" key={pointKeys[index]}>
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
