import type { CSSProperties } from "react";
import type { Window } from "../../../../shared/contract";
import type { IssueRow } from "../../../../shared/timeline";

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

export function Ruler({ window }: { window: Window }) {
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  const formatter = to - from >= 48 * 3_600_000 ? monthDay : clock;
  return (
    <div className="ruler">
      {[0, 1, 2, 3, 4].map((tick) => (
        <span key={tick}>{formatter.format(from + ((to - from) * tick) / 4)}</span>
      ))}
    </div>
  );
}

const heat = [
  "transparent",
  "var(--activity-low)",
  "var(--activity-medium)",
  "var(--activity-high)",
];

export function markerTone(kind: string) {
  if (kind.startsWith("pull.")) return "delivery";
  if (/compaction|fail|changes[-_ ]requested/i.test(kind)) return "alert";
  return "other";
}

export function coverageOffset(activityThrough: string | null, from: number, duration: number) {
  if (activityThrough === null) return 0;
  const offset = Math.max(0, Date.parse(activityThrough) - from);
  return offset < duration ? offset : null;
}

export const incompleteActivity = "Activity coverage incomplete in the shaded area.";

export function ActivityCoverageTail({ start }: { start: number }) {
  return (
    <span
      className="activity-coverage-tail"
      aria-hidden="true"
      style={{ insetInlineStart: `${start}%` }}
    />
  );
}

export type BucketRange = { first: number; last: number };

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
}: {
  buckets: number[] | null;
  ceiling: number;
  marks?: IssueRow["marks"];
  inspect: (button: HTMLButtonElement, range?: BucketRange) => void;
  label: string;
  bucketMs: number;
  duration: number;
  activityFrom?: string;
  activityThrough?: string | null;
}) {
  const peak = buckets === null ? null : Math.max(0, ...buckets);
  const denom = Math.max(1, duration);
  const uncovered =
    buckets !== null && activityFrom !== undefined
      ? coverageOffset(activityThrough ?? null, Date.parse(activityFrom), duration)
      : null;
  const activityLabel =
    peak === null
      ? "Activity density unavailable"
      : peak === 0 && uncovered !== null
        ? "No activity recorded"
        : `Peak ${peak} sessions with recorded activity per bucket`;
  const shade = (count: number) =>
    count === 0 ? 0 : count === 1 ? 1 : count >= ceiling / 2 ? 3 : 2;
  const stops: string[] = [];
  let start = 0;
  for (let i = 1; buckets && i <= buckets.length; i++) {
    const intensity = shade(buckets[start] ?? 0);
    if (i < buckets.length && shade(buckets[i] ?? 0) === intensity) continue;
    const color = heat[intensity];
    stops.push(
      `${color} ${(100 * start * bucketMs) / denom}% ${Math.min(100, (100 * i * bucketMs) / denom)}%`
    );
    start = i;
  }
  const priority = new Map<number, "alert" | "delivery">();
  for (const { bucket, kind } of marks ?? []) {
    const tone = markerTone(kind);
    if (tone !== "other" && (tone === "delivery" || !priority.has(bucket)))
      priority.set(bucket, tone);
  }
  const offset = (bucket: number) => Math.min(duration, bucket * bucketMs + bucketMs / 2) / denom;
  const density = (
    <span
      className="lane-heat"
      style={{
        backgroundImage:
          stops.length > 0
            ? `linear-gradient(to right, ${stops.join(",")}, transparent 100%)`
            : undefined,
      }}
    />
  );
  const description =
    uncovered === null ? activityLabel : `${activityLabel}. ${incompleteActivity}`;
  const coverage =
    uncovered === null ? null : <ActivityCoverageTail start={(100 * uncovered) / denom} />;
  if (!marks)
    return (
      <div className="lane" role="img" aria-label={description}>
        {density}
        {coverage}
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
        const at = event.clientX - box.left;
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
      {density}
      {coverage}
      {[...priority].map(([bucket, tone]) => (
        <span
          className="marker-tick"
          aria-hidden="true"
          data-tone={tone}
          key={bucket}
          style={{ "--marker-x": `${100 * offset(bucket)}%` } as CSSProperties}
        />
      ))}
    </button>
  );
}
