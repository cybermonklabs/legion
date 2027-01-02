import type { CSSProperties } from "react";
import type { Window } from "../../../../shared/contract";
import { countLabel, type IssueRow, markerTone } from "../../../../shared/timeline";

const clock = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const monthDay = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  timeZone: "UTC",
});

export function Ruler({ window, now }: { window: Window; now: boolean }) {
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const formatter = to - from >= 48 * 3_600_000 ? monthDay : clock;
  return (
    <div className="ruler">
      {[0, 1, 2, 3, 4].map((tick) => {
        const at = formatter.format(to - ((to - from) * tick) / 4);
        return tick === 0 && now ? (
          <span key={tick} className="ruler-now" title={`${at} UTC`}>
            Now
          </span>
        ) : (
          <span key={tick}>{at}</span>
        );
      })}
    </div>
  );
}

export { markerTone };

export function coverageOffset(activityThrough: string | null, from: number, duration: number) {
  if (activityThrough === null) return 0;
  const offset = Math.max(0, Date.parse(activityThrough) - from);
  return offset < duration ? offset : null;
}

export const incompleteActivity = "Activity coverage incomplete in the shaded area.";

export function ActivityCoverageTail({ width }: { width: number }) {
  return (
    <span className="activity-coverage-tail" aria-hidden="true" style={{ width: `${width}%` }} />
  );
}

export type BucketRange = { first: number; last: number };

export interface AgentBar {
  from: number;
  to: number;
  subagents: readonly number[] | null;
  subagentsReason?: string;
  subagentCeiling: number;
  compactions: readonly number[];
}

const base = 24;
const round = (value: number) => Math.round(value * 100) / 100;

export function stepPath(
  heights: readonly number[],
  bucketMs: number,
  duration: number,
  keep: (bucket: number) => boolean = () => true
) {
  const denom = Math.max(1, duration);
  let path = "";
  let start = 0;
  while (start < heights.length) {
    const height = keep(start) ? (heights[start] ?? 0) : 0;
    let end = start + 1;
    while (end < heights.length && (keep(end) ? (heights[end] ?? 0) : 0) === height) end++;
    const left = 1000 * (1 - Math.min(denom, end * bucketMs) / denom);
    const right = 1000 * (1 - Math.min(denom, start * bucketMs) / denom);
    if (height > 0 && left < right)
      path += `M${round(left)} 100V${round(100 - height)}H${round(right)}V100Z`;
    start = end;
  }
  return path;
}

export function Lane({
  buckets,
  ceiling,
  marks,
  inspect,
  label,
  bucketMs,
  duration,
  activityFrom,
  activityThrough,
  now = false,
  tone,
  unknown,
  atLeast = false,
  agent,
}: {
  buckets: number[] | null;
  ceiling: number;
  marks?: IssueRow["marks"];
  inspect?: (button: HTMLButtonElement, range?: BucketRange) => void;
  label: string;
  bucketMs: number;
  duration: number;
  activityFrom?: string;
  activityThrough?: string | null;
  now?: boolean;
  tone?: string;
  unknown?: string;
  atLeast?: boolean;
  agent?: AgentBar;
}) {
  const peak = buckets === null ? null : Math.max(0, ...buckets);
  const denom = Math.max(1, duration);
  const uncovered =
    buckets !== null && activityFrom !== undefined
      ? coverageOffset(activityThrough ?? null, Date.parse(activityFrom), duration)
      : null;
  const compactions = agent?.compactions ?? [];
  const drawn = agent
    ? compactions.map((bucket) => ({ bucket, kind: "compaction" }))
    : (marks ?? []);
  const priority = new Map<number, "alert" | "delivery">();
  for (const { bucket, kind } of drawn) {
    const tone = markerTone(kind);
    if (tone !== "other" && (tone === "delivery" || !priority.has(bucket)))
      priority.set(bucket, tone);
  }
  const offset = (bucket: number) => Math.min(duration, bucket * bucketMs + bucketMs / 2) / denom;
  let description: string;
  let chart: string[] = [];
  if (agent) {
    const inSpan = (bucket: number) =>
      bucket * bucketMs < agent.to && (bucket + 1) * bucketMs > agent.from;
    const count = Array.from(buckets ?? [], (_, bucket) => agent.subagents?.[bucket] ?? 0);
    const heights = count.map(
      (value) =>
        base + ((100 - base) * Math.min(value, agent.subagentCeiling)) / agent.subagentCeiling
    );
    const active = (bucket: number) => inSpan(bucket) && (buckets?.[bucket] ?? 0) > 0;
    chart = [
      stepPath(heights, bucketMs, duration, (bucket) => inSpan(bucket) && !active(bucket)),
      stepPath(heights, bucketMs, duration, active),
    ];
    const most = Math.max(0, ...count);
    const subagentWords =
      agent.subagents === null
        ? `Subagents not known${agent.subagentsReason ? `: ${agent.subagentsReason}` : ""}`
        : most === 0
          ? "No subagents"
          : `Up to ${countLabel(most, "subagent")} at once`;
    description = `${subagentWords}. ${countLabel(compactions.length, "compaction")}.`;
  } else {
    chart = [
      "",
      buckets === null
        ? ""
        : stepPath(
            buckets.map((value) => (100 * value) / Math.max(1, ceiling)),
            bucketMs,
            duration
          ),
    ];
    description =
      unknown !== undefined
        ? `Agents not known. ${unknown}`
        : peak === null
          ? "Activity density unavailable"
          : peak === 0 && uncovered !== null
            ? "No activity recorded"
            : `${atLeast ? "At least" : "Up to"} ${countLabel(peak, "agent")} at once`;
  }
  if (uncovered !== null) description = `${description}. ${incompleteActivity}`;
  const plot = (
    <svg
      className="lane-plot"
      viewBox="0 0 1000 100"
      preserveAspectRatio="none"
      aria-hidden="true"
      data-unknown={unknown === undefined ? undefined : ""}
      style={tone ? ({ "--lane-tone": tone } as CSSProperties) : undefined}
    >
      {chart[0] && <path className="lane-idle" d={chart[0]} />}
      {chart[1] && <path className="lane-fill" d={chart[1]} />}
    </svg>
  );
  const coverage =
    uncovered === null ? null : (
      <ActivityCoverageTail width={(100 * (duration - uncovered)) / denom} />
    );
  const nowLine = now ? <span className="lane-now" aria-hidden="true" /> : null;
  const ticks = [...priority].map(([bucket, tone]) => (
    <span
      className="marker-tick"
      aria-hidden="true"
      data-tone={tone}
      key={bucket}
      style={{ "--marker-x": `${round(100 * (1 - offset(bucket)))}%` } as CSSProperties}
    />
  ));
  if (!inspect || (drawn.length === 0 && agent))
    return (
      <div className="lane" role="img" aria-label={description}>
        {plot}
        {coverage}
        {nowLine}
        {ticks}
      </div>
    );

  return (
    <button
      className="lane lane-events"
      type="button"
      aria-label={`Inspect events for ${label}`}
      aria-description={description}
      onClick={(event) => {
        const button = event.currentTarget;
        const box = button.getBoundingClientRect();
        // Keyboard activation opens all events. Pointer activation selects nearby milestones.
        if (event.detail === 0 || box.width === 0) return inspect(button);
        const at = box.right - event.clientX;
        let first = Number.POSITIVE_INFINITY;
        let last = -1;
        for (const bucket of priority.keys()) {
          const x = Math.min(box.width - 6, Math.max(6, offset(bucket) * box.width));
          if (Math.abs(x - at) <= 8) {
            first = Math.min(first, bucket);
            last = Math.max(last, bucket);
          }
        }
        inspect(button, first <= last ? { first, last } : undefined);
      }}
    >
      {plot}
      {coverage}
      {nowLine}
      {ticks}
    </button>
  );
}
