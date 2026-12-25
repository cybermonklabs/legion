import { BarChart } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { CanvasRenderer } from "echarts/renderers";
import { useEffect, useRef } from "react";
import type { WorkSummary } from "../../../../server/surfaces/agent-work/contract";
import { type MeasureCoverage, measureValue, period, stamp } from "./format";

use([BarChart, GridComponent, TooltipComponent, CanvasRenderer]);

type Bucket = WorkSummary["messageBuckets"][number];

export default function MessageChart({
  buckets,
  coverage,
  highlight,
  onSelect,
}: {
  buckets: Bucket[];
  coverage: MeasureCoverage;
  highlight?: { from: string; to: string };
  onSelect: (bucket: Bucket) => void;
}) {
  const element = useRef<HTMLDivElement>(null);
  const selectBucket = useRef(onSelect);
  const from = highlight && Date.parse(highlight.from);
  const to = highlight && Date.parse(highlight.to);
  useEffect(() => {
    selectBucket.current = onSelect;
  }, [onSelect]);
  useEffect(() => {
    if (!element.current) return;
    const container = element.current;
    const chart = init(container, undefined, { renderer: "canvas" });
    const peakBuckets = buckets.map(
      (bucket) =>
        from !== undefined &&
        to !== undefined &&
        Date.parse(bucket.from) < to &&
        Date.parse(bucket.to) > from
    );
    const options = () => {
      const style = getComputedStyle(container);
      const muted = style.getPropertyValue("--color-text-muted").trim();
      const border = style.getPropertyValue("--color-border").trim();
      const bars = style.getPropertyValue("--color-border-choice").trim();
      const accent = style.getPropertyValue("--color-accent").trim();
      chart.setOption({
        aria: { enabled: false },
        animation: false,
        grid: { top: 10, right: 10, bottom: 28, left: 46 },
        xAxis: {
          type: "category",
          data: buckets.map((bucket) => bucket.from),
          axisLabel: {
            color: muted,
            fontSize: 12,
            hideOverlap: true,
            formatter: (value: string) => stamp(value),
          },
          axisLine: { lineStyle: { color: border } },
          axisTick: { show: false },
        },
        yAxis: {
          type: "value",
          min: 0,
          minInterval: 1,
          splitNumber: 3,
          axisLabel: { color: muted, fontSize: 12 },
          splitLine: { lineStyle: { color: border } },
        },
        tooltip: {
          trigger: "item",
          renderMode: "richText",
          confine: true,
          valueFormatter: (value: unknown) =>
            typeof value === "number" ? measureValue(value, coverage) : String(value),
        },
        series: [
          {
            type: "bar",
            name: coverage === "complete" ? "Delivered messages" : "Recorded deliveries",
            barMaxWidth: 40,
            data: buckets.map((bucket, index) => ({
              name: period(bucket.from, bucket.to, true),
              value: bucket.count,
              itemStyle: { color: peakBuckets[index] ? accent : bars },
            })),
          },
        ],
      });
    };
    options();
    chart.on("click", (event) => {
      const bucket = buckets[event.dataIndex];
      if (bucket) selectBucket.current(bucket);
    });
    const observer = new ResizeObserver(() => chart.resize());
    observer.observe(container);
    const theme = matchMedia("(prefers-color-scheme: dark)");
    theme.addEventListener("change", options);
    return () => {
      theme.removeEventListener("change", options);
      observer.disconnect();
      chart.dispose();
    };
  }, [buckets, from, to, coverage]);
  return <div className="agent-work-chart" ref={element} aria-hidden="true" />;
}
