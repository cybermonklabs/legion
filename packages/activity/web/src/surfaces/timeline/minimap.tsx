import { BarChart } from "echarts/charts";
import { BrushComponent, GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";
import { useEffect, useRef } from "react";
import type { Window } from "../../../../shared/contract";
import { stamp } from "./present";

use([BarChart, GridComponent, BrushComponent, TooltipComponent, CanvasRenderer]);

export default function Minimap({
  window,
  bucketMs,
  density,
  zoom,
}: {
  window: Window;
  bucketMs: number;
  density: number[];
  zoom: (window: Window) => void;
}) {
  const element = useRef<HTMLDivElement>(null);
  const applyZoom = useRef(zoom);
  useEffect(() => {
    applyZoom.current = zoom;
  }, [zoom]);
  useEffect(() => {
    if (!element.current || density.length === 0) return;
    const chart = init(element.current, undefined, { renderer: "canvas" });
    const from = Date.parse(window.from);
    const to = Date.parse(window.to);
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
        { type: "bar", name: "Sessions with activity", data: density, barCategoryGap: "14%" },
      ],
    });
    setColors();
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
          applyZoom.current({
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
  }, [window, bucketMs, density]);
  return (
    <div
      role="img"
      aria-label="Activity density. Drag across the chart to narrow the window."
      className="minimap-plot"
      ref={element}
    />
  );
}
