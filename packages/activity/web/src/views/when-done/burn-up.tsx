import { LineChart } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { SVGRenderer } from "echarts/renderers";
import { useEffect, useRef } from "react";
import type { ThroughputForecast } from "../../../../server/views/throughput";

use([LineChart, GridComponent, TooltipComponent, SVGRenderer]);

export function BurnUp({ points }: { points: ThroughputForecast["chart"] }) {
  const container = useRef<HTMLDivElement>(null);
  const last = points.at(-1);
  const hasHistory = points[0]?.[0] !== last?.[0];
  useEffect(() => {
    const node = container.current;
    if (!node || !hasHistory) return;
    const chart = init(node, undefined, { renderer: "svg" });
    const theme = getComputedStyle(node);
    const foreground = theme.getPropertyValue("--color-text").trim();
    const muted = theme.getPropertyValue("--color-text-muted").trim();
    const border = theme.getPropertyValue("--color-border").trim();
    const background = theme.getPropertyValue("--color-bg").trim();
    chart.setOption({
      useUTC: true,
      animation: false,
      grid: { top: 9, left: 30, right: 14, bottom: 22 },
      xAxis: {
        type: "time",
        splitNumber: 4,
        axisLabel: { color: muted, hideOverlap: true },
        axisTick: { show: false },
        axisLine: { lineStyle: { color: border } },
      },
      yAxis: {
        type: "value",
        splitNumber: 2,
        minInterval: 1,
        axisLabel: { color: muted },
        splitLine: { lineStyle: { color: border } },
      },
      tooltip: {
        trigger: "axis",
        renderMode: "richText",
        confine: true,
        backgroundColor: background,
        textStyle: { color: foreground },
      },
      series: [
        {
          name: "Done",
          type: "line",
          step: "end",
          showSymbol: false,
          itemStyle: { color: foreground },
          data: points.map(([time, done]) => [time, done]),
        },
        {
          name: "Open",
          type: "line",
          step: "end",
          showSymbol: false,
          lineStyle: { type: "dashed" },
          itemStyle: { color: muted },
          data: points.map(([time, , open]) => [time, open]),
        },
      ],
    });
    const observer = new ResizeObserver(() => chart.resize());
    observer.observe(node);
    return () => {
      observer.disconnect();
      chart.dispose();
    };
  }, [points, hasHistory]);
  if (!last || !hasHistory) return null;
  return (
    <figure className="shrink-0 rounded-lg border border-border bg-surface px-2 pt-2">
      <figcaption className="flex flex-wrap items-center gap-x-4 px-2 text-xs text-text-muted">
        <span className="font-semibold text-text">Issues over time</span>
        <span className="inline-flex items-center gap-1">
          <span className="w-4 border-t-2 border-text" aria-hidden="true" />
          {last[1]} done
        </span>
        <span className="inline-flex items-center gap-1">
          <span className="w-4 border-t-2 border-dashed border-text-muted" aria-hidden="true" />
          {last[2]} open
        </span>
      </figcaption>
      <div
        ref={container}
        role="img"
        aria-label="Issue counts over time in UTC. The solid line shows done issues. The dashed line shows open issues."
        className="h-24 w-full"
      />
    </figure>
  );
}
