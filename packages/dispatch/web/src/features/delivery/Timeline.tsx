import type { EChartsType } from "echarts/core";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";

import type {
  DeliveryComponent,
  DeliveryPR,
  DeliveryRun,
  DeliverySessionGroup,
} from "../../api/types";
import { brushBand, textMutedOnCanvas } from "../../theme/classes";
import { useColorTokens } from "../../theme/color-tokens";
import { borderDefault, surfaceBg } from "../../theme/shell-classes";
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

const GLOBAL_DEPLOY_X = 0.15;
const GLOBAL_FAILURE_X = 0.85;
const GLOBAL_WAITING_X0 = 0.15;
const GLOBAL_WAITING_X1 = 0.85;
const INITIAL_VISIBLE_MS = 5 * 86_400_000;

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
  waiting: readonly WaitingMerge[];
  runs: readonly DeliveryRun[];
  window: { start: string; end: string };
  colorBy: ColorFacet;
  colorScale: ReadonlyMap<string, SeriesToken>;
  lanes: boolean;
  filters: Filters;
  components: Readonly<Record<string, DeliveryComponent>>;
  sessionGroups: readonly DeliverySessionGroup[];
  chosen: readonly string[];
  onSelect: (selection: TimelineSelection) => void;
  onBrush: (range: { start: string; end: string }) => void;
}

type ChartPoint =
  | { kind: "pr"; id: string; tip: string }
  | { kind: "deploy" | "failure"; id: number; tip: string };

function chartPoint(data: unknown): ChartPoint | null {
  if (typeof data !== "object" || data === null) return null;
  if (!("kind" in data) || !("id" in data) || !("tip" in data)) return null;
  const { kind, id, tip } = data;
  if (typeof tip !== "string") return null;
  if (kind === "pr" && typeof id === "string") return { kind, id, tip };
  if ((kind === "deploy" || kind === "failure") && typeof id === "number") return { kind, id, tip };
  return null;
}

function jitterFor(id: string): number {
  let hash = 0;
  for (let i = 0; i < id.length; i++) hash = (hash * 31 + id.charCodeAt(i)) >>> 0;
  return (hash % 100) / 100;
}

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
  const [chart, setChart] = useState<EChartsType | undefined>(undefined);
  const encodeHTMLRef = useRef<(text: string) => string>((text) => text);
  const lastWindowKeyRef = useRef<string | null>(null);
  const justBrushedRef = useRef(false);
  const [containerWidth, setContainerWidth] = useState(900);
  const [dragBand, setDragBand] = useState<{ y0: number; y1: number } | null>(null);
  const colors = useColorTokens(TIMELINE_COLOR_TOKENS);

  const windowStartMs = new Date(timeWindow.start).getTime();
  const windowEndMs = new Date(timeWindow.end).getTime();

  const boundsRef = useRef({ start: windowStartMs, end: windowEndMs });
  boundsRef.current = { start: windowStartMs, end: windowEndMs };
  const onSelectRef = useRef(onSelect);
  onSelectRef.current = onSelect;
  const onBrushRef = useRef(onBrush);
  onBrushRef.current = onBrush;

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

  const keyToLaneKey = useMemo(() => {
    const map = new Map<string, string>();
    const shownKeys = new Set(laneList.map((lane) => lane.key));
    for (const pr of prs) {
      const key = colorKeyFor(pr, colorBy);
      map.set(key, shownKeys.has(key) ? key : OTHER_LANE);
    }
    return map;
  }, [prs, colorBy, laneList]);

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

  const summary = `Delivery timeline, ${new Date(windowStartMs).toLocaleString()} to ${new Date(windowEndMs).toLocaleString()}: ${deploys.length} production deploys, ${failures.length} pipeline failures, ${prs.length} merged pull requests, ${waitingPoints[0]?.count ?? 0} waiting to deploy at the start. The List view holds the same pull requests as a table, each deployed one linking its deploy.`;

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

      const onWheel = (event: WheelEvent) => {
        if (!event.ctrlKey) return;
        event.preventDefault();
        event.stopPropagation();
        const rect = el.getBoundingClientRect();
        const pointerTime = instance.convertFromPixel({ yAxisIndex: 0 }, event.clientY - rect.top);
        if (typeof pointerTime !== "number" || Number.isNaN(pointerTime)) return;
        const option: unknown = instance.getOption();
        const dataZoomOption =
          option &&
          typeof option === "object" &&
          "dataZoom" in option &&
          Array.isArray(option.dataZoom)
            ? option.dataZoom[0]
            : undefined;
        const { start: boundStart, end: boundEnd } = boundsRef.current;
        const curStart =
          dataZoomOption &&
          typeof dataZoomOption === "object" &&
          typeof dataZoomOption.startValue === "number"
            ? dataZoomOption.startValue
            : boundStart;
        const curEnd =
          dataZoomOption &&
          typeof dataZoomOption === "object" &&
          typeof dataZoomOption.endValue === "number"
            ? dataZoomOption.endValue
            : boundEnd;
        const factor = event.deltaY < 0 ? 1 / 1.15 : 1.15;
        const newStart = Math.max(boundStart, pointerTime - (pointerTime - curStart) * factor);
        const newEnd = Math.min(boundEnd, pointerTime + (curEnd - pointerTime) * factor);
        if (newEnd - newStart < 60_000) return;
        instance.dispatchAction({ type: "dataZoom", startValue: newStart, endValue: newEnd });
      };
      el.addEventListener("wheel", onWheel, { capture: true, passive: false });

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
        const range = brushWindow(
          instance.convertFromPixel({ yAxisIndex: 0 }, start.y),
          instance.convertFromPixel({ yAxisIndex: 0 }, event.offsetY)
        );
        if (range === null) return;
        justBrushedRef.current = true;
        onBrushRef.current(range);
      };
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
  }, []);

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
        grid: { left: LEFT_AXIS_WIDTH, right: RIGHT_SLIDER_WIDTH, top: 8, bottom: 8 },
        xAxis: { type: "value", min: 0, max: totalLanes, show: false },
        yAxis: {
          type: "time",
          min: windowStartMs,
          max: windowEndMs,
          axisLine: { lineStyle: { color: colors["--color-chart-axis"] } },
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

  return (
    <div className="flex min-h-0 w-full flex-1 flex-col select-none">
      {}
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
      {}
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
