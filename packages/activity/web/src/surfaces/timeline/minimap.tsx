import { BarChart } from "echarts/charts";
import { BrushComponent, GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";
import { useEffect, useRef } from "react";
import type { Window } from "../../../../shared/contract";
import { minimapPlotClass } from "../../../../shared/page-markers";
import { ActivityCoverageTail, coverageOffset, incompleteActivity } from "./plot";
import { stamp } from "./present";

use([BarChart, GridComponent, BrushComponent, TooltipComponent, CanvasRenderer]);

export default function Minimap({
  window,
  bucketMs,
  density,
  zoom,
  activityThrough,
  drawn,
}: {
  window: Window;
  bucketMs: number;
  density: number[];
  zoom?: (window: Window) => void;
  activityThrough?: string | null;
  /** Called with `density` once the chart has drawn it, or at once when there is nothing to draw. */
  drawn?: (density: number[]) => void;
}) {
  const element = useRef<HTMLDivElement>(null);
  const applyZoom = useRef(zoom);
  const reportDrawn = useRef(drawn);
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const duration = to - from;
  const uncovered =
    activityThrough !== undefined && density.length > 0
      ? coverageOffset(activityThrough, from, duration)
      : null;
  let start: number | null = null;
  if (uncovered !== null) {
    // ECharts draws equal-width categories even when the last bucket is shorter.
    const category = Math.floor(uncovered / bucketMs);
    const categoryStart = category * bucketMs;
    const fraction = (uncovered - categoryStart) / Math.min(bucketMs, duration - categoryStart);
    start = (100 * (category + fraction)) / density.length;
  }
  useEffect(() => {
    applyZoom.current = zoom;
    reportDrawn.current = drawn;
  }, [zoom, drawn]);
  useEffect(() => {
    if (!element.current) return;
    if (density.length === 0) {
      reportDrawn.current?.(density);
      return;
    }
    const chart = init(element.current, undefined, { renderer: "canvas" });
    const range = Array.from(density, (_, i) => stamp(from + i * bucketMs));
    const setColors = () => {
      if (!element.current) return;
      const style = getComputedStyle(element.current);
      chart.setOption({
        brush: { brushStyle: { borderWidth: 1, borderColor: style.color, color: "transparent" } },
        series: [{ itemStyle: { color: style.color } }],
      });
    };
    chart.setOption({
      animation: false,
      grid: { top: 4, bottom: 1, left: 0, right: 0 },
      xAxis: { type: "category", data: range, show: false },
      yAxis: { type: "value", show: false },
      tooltip: { trigger: "axis", renderMode: "richText", confine: true },
      brush: {
        toolbox: [],
        xAxisIndex: 0,
        brushMode: "single",
        throttleType: "debounce",
        throttleDelay: 60,
      },
      series: [
        {
          type: "bar",
          name: "Sessions with recorded activity",
          data: density,
          barCategoryGap: "14%",
        },
      ],
    });
    setColors();
    // ECharts draws an option it is given at once, so the chart is on the canvas now.
    reportDrawn.current?.(density);
    const media = matchMedia("(prefers-color-scheme: dark)");
    media.addEventListener("change", setColors);
    const observer = new ResizeObserver(() => chart.resize());
    observer.observe(element.current);
    if (density.length > 1) {
      chart.dispatchAction({
        type: "takeGlobalCursor",
        key: "brush",
        brushOption: { brushType: "lineX", brushMode: "single" },
      });
      chart.on("brushEnd", (event: unknown) => {
        if (
          !event ||
          typeof event !== "object" ||
          !("areas" in event) ||
          !Array.isArray(event.areas)
        )
          return;
        const area: unknown = event.areas[0];
        if (
          !area ||
          typeof area !== "object" ||
          !("coordRange" in area) ||
          !Array.isArray(area.coordRange)
        )
          return;
        const [low, high]: unknown[] = area.coordRange;
        if (
          typeof low !== "number" ||
          typeof high !== "number" ||
          !Number.isInteger(low) ||
          !Number.isInteger(high) ||
          low < 0 ||
          high >= density.length ||
          low >= high
        )
          return;
        const start = from + low * bucketMs;
        const end = Math.min(to, from + (high + 1) * bucketMs);
        if (start < end && (start !== from || end !== to)) {
          applyZoom.current?.({
            from: new Date(start).toISOString(),
            to: new Date(end).toISOString(),
          });
        }
        chart.dispatchAction({ type: "brush", areas: [] });
      });
    }
    return () => {
      media.removeEventListener("change", setColors);
      observer.disconnect();
      chart.dispose();
    };
  }, [from, to, bucketMs, density]);
  return (
    <div
      role="img"
      aria-label={`Activity density.${zoom ? " Drag across the chart to narrow the window." : ""}${
        start === null ? "" : ` ${incompleteActivity}`
      }`}
      aria-disabled={zoom === undefined || undefined}
      className="minimap-frame"
    >
      <div className={minimapPlotClass} ref={element} />
      {start !== null && <ActivityCoverageTail start={start} />}
    </div>
  );
}
