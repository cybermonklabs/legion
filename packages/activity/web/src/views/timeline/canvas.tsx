import type { VirtualItem } from "@tanstack/react-virtual";
import { CustomChart, type CustomSeriesOption } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";
import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import type {
  ActivityPhase,
  MarkerSource,
  TimelineMarker,
  TimelineSession,
} from "../../../../shared/timeline";
import type { Lane } from "./rows";

use([CustomChart, GridComponent, TooltipComponent, CanvasRenderer]);

export const rowHeight = 36;
export const phaseColor: Record<ActivityPhase, string> = {
  model: "#7460cf",
  tool: "#198e84",
  waiting: "#ba7324",
};
export const markerColor: Record<MarkerSource, string> = {
  dispatch: "#5271bc",
  legion: "#9466c4",
  github: "#198e84",
  compaction: "#ca6242",
};
export type Extent = [from: number, to: number];
export type Selection =
  | {
      session: Pick<TimelineSession, "id" | "label" | "link"> & {
        host?: string;
        tie?: TimelineSession["tie"];
      };
    }
  | { markers: TimelineMarker[]; title: string; issue?: string; issueLink?: string };

type Value = [number, number, number, string, number?];
interface Point {
  value: Value;
  selection: Selection;
}
const tipTime = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
const phaseName: Readonly<Record<string, string>> = {
  model: "Model turn",
  tool: "Tool call",
  waiting: "Waiting",
};
interface CanvasProps {
  lanes: Lane[];
  rows: VirtualItem[];
  range: Extent;
  scrollTop: number;
  scrollRef: RefObject<HTMLDivElement | null>;
  onPan: (fraction: number) => void;
  onZoom: (factor: number, center: number) => void;
  onSelect: (selection: Selection) => void;
}

const renderBar: NonNullable<CustomSeriesOption["renderItem"]> = (_params, api) => {
  const phase = api.ordinalRawValue(3) as ActivityPhase;
  const [left = 0, center = 0] = api.coord([api.value(0), api.value(2)]);
  const [right = 0] = api.coord([api.value(1), api.value(2)]);
  const width = Math.max(right - left, 3);
  const offset = phase === "model" ? -6 : phase === "waiting" ? 3 : -2;
  return {
    type: "rect",
    shape: { x: left, y: center + offset, width, height: phase === "model" ? 4 : 6, r: 2 },
    style: { fill: phaseColor[phase], opacity: 0.92 },
  };
};

const renderMarker: NonNullable<CustomSeriesOption["renderItem"]> = (_params, api) => {
  const [x = 0, row = 0] = api.coord([api.value(0), api.value(2)]);
  const source = api.ordinalRawValue(3) as MarkerSource;
  const center =
    row + (source === "dispatch" ? -9 : source === "legion" ? 0 : source === "github" ? 9 : -12);
  const cluster = Number(api.value(4)) > 1;
  const size = cluster ? 5.5 : source === "compaction" ? 4 : 4.5;
  return {
    type: "polygon",
    shape: {
      points: [
        [x, center - size],
        [x + size, center],
        [x, center + size],
        [x - size, center],
      ],
    },
    style: {
      fill: cluster ? "transparent" : markerColor[source],
      stroke: markerColor[source],
      lineWidth: cluster ? 2 : 1,
    },
  };
};

function visiblePoints(props: CanvasProps, width: number) {
  const [from, to] = props.range;
  const span = to - from;
  const bars: Point[] = [];
  const markers: Point[] = [];
  for (const row of props.rows) {
    const lane = props.lanes[row.index];
    if (!lane) continue;
    const y = row.start + row.size / 2;
    if ("session" in lane) {
      const seen = new Set<string>();
      const selection = { session: lane.session };
      for (const [start, end, phase] of lane.session.spans) {
        if (end < from || start >= to) continue;
        const left = Math.floor(((Math.max(from, start) - from) * width) / span);
        const right = Math.floor(((Math.min(to, end) - from) * width) / span);
        const signature = `${phase}:${left}:${right}`;
        if (seen.has(signature)) continue;
        seen.add(signature);
        bars.push({ value: [start, end, y, phase], selection });
      }
    }
    const clusters = new Map<string, TimelineMarker[]>();
    for (const marker of lane.markers) {
      if (marker.at < from || marker.at >= to) continue;
      const bin = `${marker.source}:${Math.floor(((marker.at - from) * width) / span / 14)}`;
      const cluster = clusters.get(bin);
      if (cluster) cluster.push(marker);
      else clusters.set(bin, [marker]);
    }
    for (const cluster of clusters.values()) {
      const first = cluster[0];
      if (!first) continue;
      const title = cluster.length > 1 ? `${cluster.length} events` : first.label;
      markers.push({
        value: [first.at, first.at, y, first.source, cluster.length],
        selection: { markers: cluster, title },
      });
    }
  }
  return { bars, markers };
}

export function TimelineCanvas(props: CanvasProps) {
  const container = useRef<HTMLDivElement>(null);
  const chart = useRef<ReturnType<typeof init> | null>(null);
  const current = useRef(props);
  const points = useRef<{ bars: Point[]; markers: Point[] }>({ bars: [], markers: [] });
  const [size, setSize] = useState({ width: 0, height: 0 });
  current.current = props;

  useLayoutEffect(() => {
    const element = container.current;
    if (!element) return;
    const instance = init(element, undefined, { renderer: "canvas", useDirtyRect: true });
    chart.current = instance;
    let pointer: { x: number; moved: boolean } | null = null;
    let suppressClick = false;
    instance.on("click", (event) => {
      if (suppressClick) return;
      const point = (event.seriesIndex === 0 ? points.current.bars : points.current.markers)[
        event.dataIndex
      ];
      if (point) current.current.onSelect(point.selection);
    });
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const { width, height } = entry.contentRect;
      setSize({ width, height });
      instance.resize({ width, height });
    });
    observer.observe(element);
    const controller = new AbortController();
    const opts = { signal: controller.signal };
    element.addEventListener(
      "wheel",
      (event) => {
        if (event.ctrlKey || event.metaKey || event.shiftKey) {
          event.preventDefault();
          if (event.shiftKey)
            current.current.onPan((event.deltaX || event.deltaY) / element.clientWidth);
          else
            current.current.onZoom(
              event.deltaY > 0 ? 1.3 : 1 / 1.3,
              (event.clientX - element.getBoundingClientRect().left) / element.clientWidth
            );
        } else if (event.deltaX) current.current.onPan(event.deltaX / element.clientWidth);
        else current.current.scrollRef.current?.scrollBy({ top: event.deltaY });
      },
      { ...opts, passive: false }
    );
    element.addEventListener(
      "pointerdown",
      (event) => {
        suppressClick = false;
        if (event.pointerType !== "mouse" || event.button !== 0) return;
        pointer = { x: event.clientX, moved: false };
      },
      opts
    );
    element.addEventListener(
      "pointermove",
      (event) => {
        if (!pointer || event.buttons !== 1) return;
        const dx = event.clientX - pointer.x;
        if (!pointer.moved && Math.abs(dx) < 4) return;
        pointer = { x: event.clientX, moved: true };
        suppressClick = true;
        current.current.onPan(-dx / element.clientWidth);
      },
      opts
    );
    element.addEventListener(
      "pointerup",
      () => {
        pointer = null;
      },
      opts
    );
    element.addEventListener(
      "pointerleave",
      () => {
        pointer = null;
      },
      opts
    );
    let lastTouchY: number | null = null;
    element.addEventListener(
      "touchstart",
      (event) => {
        lastTouchY = event.touches[0]?.clientY ?? null;
      },
      { ...opts, passive: true }
    );
    element.addEventListener(
      "touchmove",
      (event) => {
        const y = event.touches[0]?.clientY;
        if (event.touches.length !== 1 || y === undefined || lastTouchY === null) return;
        event.preventDefault();
        current.current.scrollRef.current?.scrollBy({ top: lastTouchY - y });
        lastTouchY = y;
      },
      { ...opts, passive: false }
    );
    return () => {
      controller.abort();
      observer.disconnect();
      instance.dispose();
      chart.current = null;
    };
  }, []);

  useEffect(() => {
    if (!chart.current || size.width < 1 || size.height < 1) return;
    const next = visiblePoints(props, Math.max(1, size.width - 16));
    points.current = next;
    const [from, to] = props.range;
    chart.current.setOption({
      animation: false,
      tooltip: {
        trigger: "item",
        renderMode: "richText",
        confine: true,
        showDelay: 180,
        formatter: (input: unknown) => {
          const event = input as { seriesIndex: number; dataIndex: number };
          const point = (event.seriesIndex === 0 ? next.bars : next.markers)[event.dataIndex];
          if (!point) return "";
          const [start, end, , kind] = point.value;
          const when = `${start === end ? tipTime.format(start) : tipTime.formatRange(start, end)} UTC`;
          return "session" in point.selection
            ? `${point.selection.session.label.replace(/[{}|]/g, "")}\n${phaseName[kind]} · ${when}`
            : `${point.selection.title.replace(/[{}|]/g, "")}\n${when}`;
        },
      },
      grid: { left: 8, top: 0, right: 8, bottom: 0 },
      xAxis: { type: "value", show: false, min: from, max: to },
      yAxis: {
        type: "value",
        show: false,
        inverse: true,
        min: props.scrollTop,
        max: props.scrollTop + size.height,
      },
      series: [
        {
          type: "custom",
          clip: true,
          dimensions: ["start", "end", "row", { name: "phase", type: "ordinal" }],
          encode: { x: [0, 1], y: 2 },
          renderItem: renderBar,
          data: next.bars.map((point) => point.value),
        },
        {
          type: "custom",
          dimensions: ["start", "end", "row", { name: "source", type: "ordinal" }, "count"],
          encode: { x: [0, 1], y: 2 },
          renderItem: renderMarker,
          data: next.markers.map((point) => point.value),
        },
      ],
    });
  }, [props, size]);
  return (
    <div
      ref={container}
      className="absolute inset-y-0 right-2 left-(--timeline-label) cursor-grab active:cursor-grabbing"
      aria-hidden="true"
    />
  );
}
