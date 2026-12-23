import type { CSSProperties } from "react";
import type { Window } from "../../../../shared/contract";
import type { IssueRow } from "../../../../shared/timeline";
import { words } from "./present";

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

export function Lane({
  buckets,
  ceiling,
  marks,
  inspect,
  label,
  bucketMs,
  duration,
}: {
  buckets: number[] | null;
  ceiling: number;
  marks?: IssueRow["marks"];
  inspect: (button: HTMLButtonElement) => void;
  label: string;
  bucketMs: number;
  duration: number;
}) {
  const peak = buckets === null ? null : Math.max(0, ...buckets);
  const denom = Math.max(1, duration);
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
  const byBucket = new Map<number, string[]>();
  for (const { bucket, kind } of marks ?? []) {
    const kinds = byBucket.get(bucket);
    if (kinds) kinds.push(kind);
    else byBucket.set(bucket, [kind]);
  }
  return (
    <div className="lane">
      <div
        className="lane-heat"
        role="img"
        aria-label={
          peak === null
            ? "Activity density unavailable"
            : `Peak ${peak} sessions with recorded activity per bucket`
        }
        style={{
          backgroundImage:
            stops.length > 0
              ? `linear-gradient(to right, ${stops.join(",")}, transparent 100%)`
              : undefined,
        }}
      />
      {[...byBucket].map(([bucket, kinds]) => {
        const title = `${[...new Set(kinds)].map(words).join(", ")} for ${label}`;
        const offset = Math.min(duration, bucket * bucketMs + bucketMs / 2);
        const tone = kinds.some((kind) => markerTone(kind) === "alert")
          ? "alert"
          : kinds.some((kind) => markerTone(kind) === "delivery")
            ? "delivery"
            : "other";
        return (
          <button
            className="marker-tick"
            data-tone={tone}
            key={bucket}
            type="button"
            title={title}
            aria-label={`Inspect events: ${title}`}
            onClick={(event) => inspect(event.currentTarget)}
            style={{ "--marker-x": `${(100 * offset) / denom}%` } as CSSProperties}
          />
        );
      })}
    </div>
  );
}
