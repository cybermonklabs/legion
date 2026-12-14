import type { EChartsType } from "echarts/core";
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";

import type {
  DeliveryComponent,
  DeliveryPR,
  DeliveryRun,
  DeliverySessionGroup,
} from "../../api/types";
import { focusedPress } from "../../components/held-press";
import { brushBand, textMutedOnCanvas } from "../../theme/classes";
import { useColorTokens } from "../../theme/color-tokens";
import {
  borderDefault,
  focusVisibleRing,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
} from "../../theme/shell-classes";
import {
  COLOR_PALETTE,
  type ColorFacet,
  colorKeyFor,
  OTHER_COLOR,
  PLACEHOLDER_COLOR,
  type SeriesToken,
} from "./lib/colorScale";
import type { Filters } from "./lib/facets";
import {
  brushWindow,
  foldLanes,
  LEFT_AXIS_WIDTH,
  MIN_LANE_WIDTH_PX,
  OTHER_LANE,
  RIGHT_SLIDER_WIDTH,
} from "./lib/lanes";
import { type WaitingMerge, waitingSeries } from "./lib/waiting";
import { shownRange, stepRange, type TimeRange, type ZoomStep, zoomHolds } from "./lib/zoom";

// ECharts is loaded only here, dynamically, through `echarts-parts.ts`, which registers only the
// parts this chart draws: it ships in a chunk that only the /delivery route's own chunk imports,
// never in the app shell. Nothing else imports `echarts-parts.ts`, and no module but it imports
// ECharts' code (this one imports its types alone).

const GLOBAL_DEPLOY_X = 0.15;
const GLOBAL_FAILURE_X = 0.85;
const GLOBAL_WAITING_X0 = 0.15;
const GLOBAL_WAITING_X1 = 0.85;
const INITIAL_VISIBLE_MS = 5 * 86_400_000; // ~5 days on first paint
/** The plot grid's top and bottom offsets, in chart pixels: the two edges a drag from one end of
 *  the plot to the other reads, and the two the brush button reads (`drawnRange`). */
const GRID_EDGE = 8;

// The chart draws on a canvas, so its colours are values, not Tailwind classes: each is read from
// its `styles.css` token, which carries its light and its dark value.
const TIMELINE_COLOR_TOKENS = [
  "--color-chart-axis",
  "--color-chart-label",
  "--color-chart-split",
  "--color-chart-outline",
  "--color-chart-deploy",
  "--color-chart-failure",
  "--color-chart-waiting",
  ...COLOR_PALETTE,
  PLACEHOLDER_COLOR,
  OTHER_COLOR,
] as const;

export type TimelineSelection =
  | { kind: "pr"; id: string }
  | { kind: "deploy"; id: number }
  | { kind: "failure"; id: number };

interface Props {
  prs: readonly DeliveryPR[];
  /** Every merge the waiting line counts, whatever the brush: the server's `waiting` and the
   *  read window's tracked merges (`waitingSeries`). */
  waiting: readonly WaitingMerge[];
  runs: readonly DeliveryRun[];
  window: { start: string; end: string };
  colorBy: ColorFacet;
  colorScale: ReadonlyMap<string, SeriesToken>;
  lanes: boolean;
  filters: Filters;
  components: Readonly<Record<string, DeliveryComponent>>;
  sessionGroups: readonly DeliverySessionGroup[];
  /** Coloured by Parent agent: the values chosen to have their own colour and lane. */
  chosen: readonly string[];
  onSelect: (selection: TimelineSelection) => void;
  onBrush: (range: { start: string; end: string }) => void;
}

/** A point the chart was handed, as a click or the tooltip reads it back: what it is, its id, and
 *  its tooltip text. */
type ChartPoint =
  | { kind: "pr"; id: string; tip: string }
  | { kind: "deploy" | "failure"; id: number; tip: string };

/** The `ChartPoint` echarts hands back for a clicked or hovered item, or null for anything else
 *  (the waiting line's points, which carry no kind). */
function chartPoint(data: unknown): ChartPoint | null {
  if (typeof data !== "object" || data === null) return null;
  if (!("kind" in data) || !("id" in data) || !("tip" in data)) return null;
  const { kind, id, tip } = data;
  if (typeof tip !== "string") return null;
  if (kind === "pr" && typeof id === "string") return { kind, id, tip };
  if ((kind === "deploy" || kind === "failure") && typeof id === "number") return { kind, id, tip };
  return null;
}

// Deterministic per-PR jitter so merges sharing a timestamp/lane don't stack exactly on top of
// one another — not cryptographic, just spread.
function jitterFor(id: string): number {
  let hash = 0;
  for (let i = 0; i < id.length; i++) hash = (hash * 31 + id.charCodeAt(i)) >>> 0;
  return (hash % 100) / 100;
}

/** The two times the plot draws at its top and bottom edges, as `instance.convertFromPixel` gives
 *  them: the range a drag from one edge of the plot to the other brushes, whatever the zoom
 *  slider's selection says (where its handles meet, ECharts draws a range around the one time). */
function drawnRange(instance: EChartsType): [unknown, unknown] {
  return [
    instance.convertFromPixel({ yAxisIndex: 0 }, GRID_EDGE),
    instance.convertFromPixel({ yAxisIndex: 0 }, instance.getHeight() - GRID_EDGE),
  ];
}

/** `next`, or `prev` itself where the two are one range, so a read that finds the range as it was
 *  draws nothing again. */
function sameRange(prev: TimeRange, next: TimeRange): TimeRange {
  return prev.start === next.start && prev.end === next.end ? prev : next;
}

/** The picture each button of the bar draws, on a 16 px grid: time runs down the axis, so Show
 *  earlier points down and Show later up. */
const BAR_GLYPHS = {
  brush: "M2 3.5h12M2 12.5h12M5 6.5h6v3H5z",
  earlier: "M8 3v10M4 9l4 4 4-4",
  later: "M8 13V3M4 7l4-4 4 4",
  zoomIn: "M7 11.5a4.5 4.5 0 1 0 0-9 4.5 4.5 0 0 0 0 9ZM10.5 10.5 14 14M7 5v4M5 7h4",
  zoomOut: "M7 11.5a4.5 4.5 0 1 0 0-9 4.5 4.5 0 0 0 0 9ZM10.5 10.5 14 14M5 7h4",
} as const;

const barButtonClass = `inline-flex min-h-[24px] min-w-[24px] shrink-0 items-center justify-center rounded border refused:cursor-default refused:opacity-40 focus-visible:outline-none focus-visible:ring-2 ${surfaceBg} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} ${focusVisibleRing}`;

/** One button of the timeline's bar: at least 24 by 24 CSS px at every font size, named by its
 *  `label`. Its press takes the focus first (`focusedPress`), so the focus stays on it where a
 *  pointer's click focuses no button, held or not; held, it does nothing and keeps the focus. */
function BarButton({
  glyph,
  held,
  label,
  onPress,
}: {
  glyph: string;
  held: boolean;
  label: string;
  onPress: () => void;
}): ReactNode {
  return (
    <button
      aria-label={label}
      className={barButtonClass}
      type="button"
      {...focusedPress(held, onPress)}
    >
      <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
        <path
          d={glyph}
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth="1.5"
        />
      </svg>
    </button>
  );
}

/** The delivery timeline: time runs down the left axis, newest at the top. One column holds the
 *  successful production deploys (sized by the PRs they shipped), the pipeline failures and the
 *  step line of merged PRs waiting for production; the merges, coloured by `colorBy` and rework
 *  drawn as diamonds, fill one more column, or one per value with swimlanes on. A plain wheel pans
 *  through time and Ctrl+wheel zooms; dragging up or down sets a brush window. The same moves
 *  are buttons: a bar above the chart holds one group, in this order: Controls (Zoom in, Zoom
 *  out, Show earlier, Show later, Set the brush window to the shown range). A zoom or a move
 *  sets the range the chart shows and never writes the brush window; a button with nothing to do
 *  is held (`zoomHolds`). */
export function Timeline({
  prs,
  waiting,
  runs,
  window: timeWindow,
  colorBy,
  colorScale,
  lanes,
  filters,
  components,
  sessionGroups,
  chosen,
  onSelect,
  onBrush,
}: Props): ReactNode {
  const containerRef = useRef<HTMLDivElement | null>(null);
  // The chart instance is state, not a ref: the data effect below depends on it, so the first
  // render after `echarts.init` resolves (asynchronously, in the mount effect) always runs the
  // data effect at least once with a ready chart.
  const [chart, setChart] = useState<EChartsType | undefined>(undefined);
  const encodeHTMLRef = useRef<(text: string) => string>((text) => text);
  const lastWindowKeyRef = useRef<string | null>(null);
  const justBrushedRef = useRef(false);
  const [containerWidth, setContainerWidth] = useState(900);
  // The band drawn while a brush drag is in progress, in chart pixels.
  const [dragBand, setDragBand] = useState<{ y0: number; y1: number } | null>(null);
  const colors = useColorTokens(TIMELINE_COLOR_TOKENS);

  const windowStartMs = new Date(timeWindow.start).getTime();
  const windowEndMs = new Date(timeWindow.end).getTime();

  // Read inside the mount effect's handlers, which otherwise close over the first render's
  // values forever.
  const bounds: TimeRange = { start: windowStartMs, end: windowEndMs };
  const boundsRef = useRef(bounds);
  boundsRef.current = bounds;
  const onSelectRef = useRef(onSelect);
  onSelectRef.current = onSelect;
  const onBrushRef = useRef(onBrush);
  onBrushRef.current = onBrush;
  // The range the chart shows, which the buttons' held states follow. It starts as the window the
  // chart is handed and is read from the chart again after each paint of a window (which sets
  // a window's range through `setOption`, with no `datazoom` event) and on each `datazoom` event.
  const [shown, setShown] = useState<TimeRange>(bounds);
  // The brush a drag sets and the brush button sets: `brushWindow` of the two times, and nothing
  // where the chart could not place an end.
  const brushTo = useCallback((t0: unknown, t1: unknown): void => {
    const range = brushWindow(t0, t1);
    if (range === null) return;
    justBrushedRef.current = true;
    onBrushRef.current(range);
  }, []);

  const laneList = useMemo(
    () =>
      foldLanes(prs, {
        colorBy,
        lanes,
        filters,
        width: containerWidth,
        components,
        sessionGroups,
        chosen,
      }),
    [prs, colorBy, lanes, filters, containerWidth, components, sessionGroups, chosen]
  );

  // Maps every original colorKeyFor() value (including ones folded into "Other") to the lane it's
  // actually drawn in — merges keep their own color regardless, only their x-position groups by
  // this.
  const keyToLaneKey = useMemo(() => {
    const map = new Map<string, string>();
    const shownKeys = new Set(laneList.map((lane) => lane.key));
    for (const pr of prs) {
      const key = colorKeyFor(pr, colorBy);
      map.set(key, shownKeys.has(key) ? key : OTHER_LANE);
    }
    return map;
  }, [prs, colorBy, laneList]);

  // +1: lane 0 is the global column.
  const laneIndex = useMemo(
    () => new Map(laneList.map((lane, i) => [lane.key, i + 1] as const)),
    [laneList]
  );

  const totalLanes = laneList.length + 1;

  const deploys = useMemo(
    () => runs.filter((run) => run.production?.conclusion === "success"),
    [runs]
  );
  const failures = useMemo(
    () =>
      runs.filter(
        (run) => (run.failed_jobs ?? []).length > 0 || run.production?.conclusion === "failure"
      ),
    [runs]
  );
  const maxDeployPRs = Math.max(1, ...deploys.map((run) => (run.prs ?? []).length));

  const waitingPoints = useMemo(() => waitingSeries(waiting, timeWindow), [waiting, timeWindow]);
  const maxWaiting = Math.max(1, ...waitingPoints.map((point) => point.count));

  // What the chart shows, for a screen reader: the host's label, and ECharts' own aria
  // description, which writes the same text onto the host once the chart initialises.
  const summary = `Delivery timeline, ${new Date(windowStartMs).toLocaleString()} to ${new Date(windowEndMs).toLocaleString()}: ${deploys.length} production deploys, ${failures.length} pipeline failures, ${prs.length} merged pull requests, ${waitingPoints[0]?.count ?? 0} waiting to deploy at the start. The List view holds the same pull requests as a table, each deployed one linking its deploy.`;

  // ECharts instance lifecycle: init once, resize on container changes, and dispose on unmount.
  // Options (series/axes) are pushed by a separate effect below, keyed on the actual data.
  useEffect(() => {
    let disposed = false;
    let cleanup: (() => void) | undefined;

    void import("./echarts-parts").then((echarts) => {
      const el = containerRef.current;
      if (disposed || el === null) return;
      const instance = echarts.init(el, undefined, { renderer: "canvas" });
      encodeHTMLRef.current = echarts.format.encodeHTML;
      setChart(instance);
      setContainerWidth(el.clientWidth);
      const observer = new ResizeObserver(() => {
        instance.resize();
        setContainerWidth(el.clientWidth);
      });
      observer.observe(el);

      instance.on("click", (params) => {
        const point = chartPoint(params.data);
        if (point === null) return;
        onSelectRef.current(
          point.kind === "pr" ? { kind: "pr", id: point.id } : { kind: point.kind, id: point.id }
        );
      });

      // Every zoom of the range (a drag of the slider, the wheel, a button) lands here.
      instance.on("datazoom", () => {
        const next = shownRange(instance.getOption(), boundsRef.current);
        setShown((prev) => sameRange(prev, next));
      });

      // Ctrl+wheel (and trackpad pinch, which Chrome delivers as ctrl+wheel) zooms the time axis
      // around the pointer; a plain wheel keeps panning through time via the "inside" dataZoom's
      // own moveOnMouseWheel below. ECharts checks each wheel behavior independently, so
      // `moveOnMouseWheel: true` fires on every wheel event whatever ctrlKey says, and a
      // config-only `zoomOnMouseWheel: 'ctrl'` would zoom AND pan on every ctrl+wheel. Capturing
      // the event here, before it reaches zrender's own wheel listener, and handling ctrl+wheel
      // entirely ourselves avoids that; preventDefault also stops the browser's page zoom.
      const onWheel = (event: WheelEvent) => {
        if (!event.ctrlKey) return;
        event.preventDefault();
        event.stopPropagation();
        const rect = el.getBoundingClientRect();
        const pointerTime = instance.convertFromPixel({ yAxisIndex: 0 }, event.clientY - rect.top);
        if (typeof pointerTime !== "number" || Number.isNaN(pointerTime)) return;
        const { start: boundStart, end: boundEnd } = boundsRef.current;
        const { start: curStart, end: curEnd } = shownRange(
          instance.getOption(),
          boundsRef.current
        );
        const factor = event.deltaY < 0 ? 1 / 1.15 : 1.15;
        const newStart = Math.max(boundStart, pointerTime - (pointerTime - curStart) * factor);
        const newEnd = Math.min(boundEnd, pointerTime + (curEnd - pointerTime) * factor);
        if (newEnd - newStart < 60_000) return;
        instance.dispatchAction({ type: "dataZoom", startValue: newStart, endValue: newEnd });
      };
      el.addEventListener("wheel", onWheel, { capture: true, passive: false });

      // Brush: manual zrender pointer tracking, not ECharts' built-in brush component, which
      // intercepts every mousedown (it calls preventDefault whether or not a drag starts) and so
      // makes clicking a dot to open its drill-down and setting a brush window mutually
      // exclusive. `convertFromPixel` takes the one y offset an axis-only finder expects. A drag
      // starts a brush only inside the plot grid: the zoom slider sits on the same canvas, at its
      // right edge, and dragging it must zoom, never set a window.
      let dragStart: { y: number } | null = null;
      const zr = instance.getZr();
      const onPointerDown = (event: { offsetX: number; offsetY: number }): void => {
        const inGrid = instance.containPixel({ gridIndex: 0 }, [event.offsetX, event.offsetY]);
        dragStart = inGrid ? { y: event.offsetY } : null;
      };
      const onPointerMove = (event: { offsetY: number }): void => {
        if (dragStart === null || Math.abs(event.offsetY - dragStart.y) < 4) return;
        setDragBand({ y0: dragStart.y, y1: event.offsetY });
      };
      const onPointerUp = (event: { offsetY: number }): void => {
        const start = dragStart;
        dragStart = null;
        setDragBand(null);
        if (start === null || Math.abs(event.offsetY - start.y) < 4) return;
        brushTo(
          instance.convertFromPixel({ yAxisIndex: 0 }, start.y),
          instance.convertFromPixel({ yAxisIndex: 0 }, event.offsetY)
        );
      };
      // A drag released outside the chart never reaches zrender's mouseup: cancel it.
      const onWindowMouseUp = (): void => {
        dragStart = null;
        setDragBand(null);
      };
      zr.on("mousedown", onPointerDown);
      zr.on("mousemove", onPointerMove);
      zr.on("mouseup", onPointerUp);
      window.addEventListener("mouseup", onWindowMouseUp);

      cleanup = () => {
        observer.disconnect();
        el.removeEventListener("wheel", onWheel, { capture: true });
        zr.off("mousedown", onPointerDown);
        zr.off("mousemove", onPointerMove);
        zr.off("mouseup", onPointerUp);
        window.removeEventListener("mouseup", onWindowMouseUp);
        instance.dispose();
      };
    });

    return () => {
      disposed = true;
      cleanup?.();
      setChart(undefined);
    };
  }, [brushTo]);

  // Data/option updates: pushed onto the live instance rather than re-creating the chart, so
  // zoom/pan state survives a filter change.
  useEffect(() => {
    if (chart === undefined) return;
    const encodeHTML = encodeHTMLRef.current;

    const mergeSeriesData = prs
      .filter((pr): pr is DeliveryPR & { merged_at: string } => pr.merged_at !== null)
      .map((pr) => {
        const key = colorKeyFor(pr, colorBy);
        const laneIdx = lanes ? (laneIndex.get(keyToLaneKey.get(key) ?? key) ?? 1) : 1;
        const x = laneIdx + 0.2 + jitterFor(pr.id) * 0.6;
        return {
          value: [x, new Date(pr.merged_at).getTime()],
          id: pr.id,
          kind: "pr" as const,
          tip: `${pr.id}: ${pr.title}`,
          symbol: pr.rework ? "diamond" : "circle",
          symbolSize: pr.rework ? 9 : 7,
          itemStyle: { color: colors[colorScale.get(key) ?? PLACEHOLDER_COLOR] },
        };
      });

    const deploySeriesData = deploys.flatMap((run) => {
      const t = run.production?.completed_at ?? run.completed_at;
      if (t === null) return [];
      const size = 6 + (14 - 6) * (Math.sqrt((run.prs ?? []).length) / Math.sqrt(maxDeployPRs));
      return [
        {
          value: [GLOBAL_DEPLOY_X, new Date(t).getTime()],
          id: run.id,
          kind: "deploy" as const,
          tip: `Run #${run.id}: ${(run.prs ?? []).length} PR(s) shipped`,
          symbolSize: size,
        },
      ];
    });

    const failureSeriesData = failures.flatMap((run) => {
      const rootJob = run.root_failing_job;
      const step = rootJob?.name ?? run.production?.conclusion ?? "failure";
      const t = rootJob?.completed_at ?? run.production?.completed_at ?? run.completed_at;
      if (t === null) return [];
      return [
        {
          value: [GLOBAL_FAILURE_X, new Date(t).getTime()],
          id: run.id,
          kind: "failure" as const,
          tip: `Run #${run.id} failed: ${step}`,
        },
      ];
    });

    const waitingSeriesData = waitingPoints.map((point) => [
      GLOBAL_WAITING_X0 + (GLOBAL_WAITING_X1 - GLOBAL_WAITING_X0) * (point.count / maxWaiting),
      new Date(point.at).getTime(),
    ]);

    const initialEnd = windowEndMs;
    const initialStart = Math.max(windowStartMs, initialEnd - INITIAL_VISIBLE_MS);

    // Only reset the visible zoom/pan range when the window itself changes (first mount, or a
    // new brush selection) — a facet/colorBy/lanes toggle or a live refetch re-runs this effect
    // with the same window and must leave the reader's scroll position alone. A brush-set window
    // shows in full (`justBrushedRef`) instead of slicing to the last INITIAL_VISIBLE_MS the way
    // the default window does on first paint.
    const windowKey = `${timeWindow.start}|${timeWindow.end}`;
    const isNewWindow = lastWindowKeyRef.current !== windowKey;
    lastWindowKeyRef.current = windowKey;
    let zoomRange: { startValue?: number; endValue?: number } = {};
    if (isNewWindow) {
      if (justBrushedRef.current) {
        zoomRange = { startValue: windowStartMs, endValue: windowEndMs };
        justBrushedRef.current = false;
      } else {
        zoomRange = { startValue: initialStart, endValue: initialEnd };
      }
    }

    chart.setOption(
      {
        animation: false,
        aria: { enabled: true, label: { description: summary } },
        grid: {
          left: LEFT_AXIS_WIDTH,
          right: RIGHT_SLIDER_WIDTH,
          top: GRID_EDGE,
          bottom: GRID_EDGE,
        },
        xAxis: { type: "value", min: 0, max: totalLanes, show: false },
        yAxis: {
          type: "time",
          min: windowStartMs,
          max: windowEndMs,
          axisLine: { lineStyle: { color: colors["--color-chart-axis"] } },
          // Object form: echarts picks the tick granularity to fit the current zoom level (day
          // ticks zoomed out, hour ticks once zoomed in); this only supplies the format per
          // granularity, so scrolled-back dates stay dated (month + day).
          axisLabel: {
            color: colors["--color-chart-label"],
            fontSize: 10,
            formatter: {
              year: "{yyyy}",
              month: "{MMM} {d}",
              day: "{MMM} {d}",
              hour: "{MMM} {d} {HH}:{mm}",
              minute: "{HH}:{mm}",
              second: "{HH}:{mm}:{ss}",
              millisecond: "{HH}:{mm}:{ss}",
              none: "{MMM} {d} {HH}:{mm}",
            },
          },
          splitLine: { lineStyle: { color: colors["--color-chart-split"] } },
        },
        dataZoom: [
          {
            type: "inside",
            yAxisIndex: 0,
            zoomOnMouseWheel: false,
            moveOnMouseWheel: true,
            moveOnMouseMove: false,
            ...zoomRange,
          },
          {
            type: "slider",
            yAxisIndex: 0,
            right: 4,
            width: 12,
            showDetail: false,
            brushSelect: false,
            ...zoomRange,
          },
        ],
        tooltip: {
          trigger: "item",
          // Whole inside the chart, whose wrapper clips (below): confined to it, and wrapping to
          // its width, since ECharts sets nowrap and a long title is wider than a phone's chart.
          confine: true,
          extraCssText: "white-space: normal; overflow-wrap: anywhere; max-width: min(24rem, 90%);",
          formatter: (params: unknown) => {
            const data =
              typeof params === "object" && params !== null && "data" in params
                ? params.data
                : undefined;
            const point = chartPoint(data);
            return point === null ? "" : encodeHTML(point.tip);
          },
        },
        series: [
          {
            name: "Waiting to deploy",
            type: "line",
            data: waitingSeriesData,
            showSymbol: false,
            step: "end",
            lineStyle: { color: colors["--color-chart-waiting"], width: 1.5 },
            silent: true,
            z: 1,
          },
          {
            name: "Deploys",
            type: "scatter",
            data: deploySeriesData,
            itemStyle: {
              color: colors["--color-chart-deploy"],
              borderColor: colors["--color-chart-outline"],
              borderWidth: 1,
            },
            z: 3,
          },
          {
            name: "Pipeline failures",
            type: "scatter",
            symbol: "triangle",
            data: failureSeriesData,
            itemStyle: {
              color: colors["--color-chart-failure"],
              borderColor: colors["--color-chart-outline"],
              borderWidth: 1,
            },
            symbolSize: 12,
            z: 3,
          },
          { name: "PR merges", type: "scatter", data: mergeSeriesData, z: 2 },
        ],
      },
      { notMerge: false }
    );
    setShown((prev) => sameRange(prev, shownRange(chart.getOption(), boundsRef.current)));
  }, [
    chart,
    prs,
    colorBy,
    lanes,
    laneIndex,
    keyToLaneKey,
    colorScale,
    deploys,
    failures,
    maxDeployPRs,
    waitingPoints,
    maxWaiting,
    windowStartMs,
    windowEndMs,
    totalLanes,
    timeWindow,
    colors,
    summary,
  ]);

  // A press of a zoom or move button: the range its step gives from the range the chart shows
  // now, set with the chart's own action, so the slider and the `datazoom` event above follow as
  // they do for a drag of the slider.
  const pressStep = (step: ZoomStep): void => {
    if (chart === undefined) return;
    const next = stepRange(shownRange(chart.getOption(), bounds), bounds, step);
    chart.dispatchAction({ type: "dataZoom", startValue: next.start, endValue: next.end });
  };
  const holds = zoomHolds(shown, bounds);

  return (
    <div className="flex min-h-0 w-full flex-1 flex-col select-none">
      {/* Lane header row: plain HTML, not echarts, so labels stay crisp and always visible
          without syncing with the chart's zoom and pan. Padding matches the echarts grid's
          left/right margins so columns line up. */}
      <div
        className={`flex border-b pb-1 text-xs ${borderDefault} ${textMutedOnCanvas}`}
        style={{ paddingLeft: LEFT_AXIS_WIDTH, paddingRight: RIGHT_SLIDER_WIDTH }}
      >
        <div
          className="flex-1 px-1 text-center leading-tight"
          style={{ minWidth: MIN_LANE_WIDTH_PX }}
          title="Successful deploys, pipeline failures, waiting-to-deploy PRs"
        >
          Deploys/fails
        </div>
        {laneList.map((lane) => (
          <div
            className="min-w-0 flex-1 px-1 text-center leading-tight"
            key={lane.key}
            style={{ minWidth: MIN_LANE_WIDTH_PX }}
            title={`${lane.label} (${lane.count})`}
          >
            <div className="line-clamp-2 break-words">{lane.label}</div>
            <div className="text-[10px] tabular-nums">{lane.count}</div>
          </div>
        ))}
      </div>
      <fieldset
        aria-label="Timeline controls"
        className="flex min-w-0 flex-wrap items-center justify-end gap-1 py-1"
      >
        <BarButton
          glyph={BAR_GLYPHS.zoomIn}
          held={holds.in}
          label="Zoom in on the timeline"
          onPress={() => pressStep("in")}
        />
        <BarButton
          glyph={BAR_GLYPHS.zoomOut}
          held={holds.out}
          label="Zoom out of the timeline"
          onPress={() => pressStep("out")}
        />
        <BarButton
          glyph={BAR_GLYPHS.earlier}
          held={holds.earlier}
          label="Show earlier on the timeline"
          onPress={() => pressStep("earlier")}
        />
        <BarButton
          glyph={BAR_GLYPHS.later}
          held={holds.later}
          label="Show later on the timeline"
          onPress={() => pressStep("later")}
        />
        <BarButton
          glyph={BAR_GLYPHS.brush}
          held={false}
          label="Set the brush window to the shown range"
          onPress={() => {
            if (chart === undefined) return;
            const [t0, t1] = drawnRange(chart);
            brushTo(t0, t1);
          }}
        />
      </fieldset>
      {/* Clipped: ECharts draws its tooltip inside the host, and its first paint at a press can
          stand past the chart's edge for a frame, which on a phone widens the layout viewport
          and scrolls the page under the finger. */}
      <div className="relative min-h-0 w-full flex-1 overflow-hidden">
        <div
          aria-label={summary}
          className={`absolute inset-0 touch-none rounded-b-lg ${surfaceBg}`}
          data-testid="delivery-chart"
          ref={containerRef}
          role="img"
        />
        {dragBand === null ? null : (
          <div
            className={`pointer-events-none absolute border-y ${brushBand}`}
            data-testid="delivery-brush-band"
            style={{
              left: LEFT_AXIS_WIDTH,
              right: RIGHT_SLIDER_WIDTH,
              top: Math.min(dragBand.y0, dragBand.y1),
              height: Math.abs(dragBand.y1 - dragBand.y0),
            }}
          />
        )}
      </div>
    </div>
  );
}
