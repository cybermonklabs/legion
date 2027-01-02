import { LineChart } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { SVGRenderer } from "echarts/renderers";
import { useEffect, useRef } from "react";
import { formatCount } from "./layout";
import { formatUtc } from "./present";

use([GridComponent, TooltipComponent, LineChart, SVGRenderer]);

/** A null count is a 0 that no receipt proves; the chart breaks its line there. */
export type CompletionPoint = {
  at: string;
  total: number | null;
  done: number | null;
  unknown: number;
};

/**
 * How the tooltip says one count: unknown when no receipt proves it, never "-" or 0, and
 * "recorded" when the series is a lower bound, as the chart values below the chart say it.
 */
export function tooltipValue(value: unknown, lowerBound: boolean): string {
  return typeof value === "number"
    ? `${formatCount(value)}${lowerBound ? " recorded" : ""}`
    : "unknown";
}

export default function CompletionsPlot({
  points,
  label,
  lowerBound,
}: {
  points: readonly CompletionPoint[];
  label: string;
  /** Each count is a lower bound: what the records hold. */
  lowerBound: boolean;
}) {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = host.current;
    if (!element) return;
    const chart = init(element, undefined, { renderer: "svg" });
    const styles = getComputedStyle(element);
    const color = (name: string) => styles.getPropertyValue(`--color-${name}`).trim();
    chart.setOption({
      animation: false,
      grid: { top: 8, right: 8, bottom: 10, left: 30 },
      tooltip: {
        trigger: "axis",
        renderMode: "richText",
        confine: true,
        valueFormatter: (value: unknown) => tooltipValue(value, lowerBound),
      },
      xAxis: {
        type: "category",
        data: points.map((point) => formatUtc(point.at)),
        boundaryGap: false,
        axisLabel: { show: false },
        axisTick: { show: false },
        axisLine: { show: false },
      },
      yAxis: {
        type: "value",
        min: 0,
        minInterval: 1,
        splitNumber: 3,
        axisLabel: { color: color("text-muted") },
        splitLine: { lineStyle: { color: color("border") } },
      },
      series: [
        {
          name: "In scope",
          type: "line",
          step: "end",
          showSymbol: false,
          data: points.map(({ total }) => total),
          itemStyle: { color: color("primary") },
          lineStyle: { type: "dashed", color: color("primary") },
        },
        {
          name: "Done",
          type: "line",
          step: "end",
          showSymbol: false,
          data: points.map(({ done }) => done),
          itemStyle: { color: color("success") },
          lineStyle: { color: color("success") },
        },
      ],
    });
    const observer = new ResizeObserver(() => chart.resize());
    observer.observe(element);
    return () => {
      observer.disconnect();
      chart.dispose();
    };
  }, [points, lowerBound]);
  return <div ref={host} className="overview-chart" role="img" aria-label={label} />;
}
