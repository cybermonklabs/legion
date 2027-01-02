import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import {
  quietSince,
  type StripAxis,
  type StripBucket,
  type StripSpan,
  stripMarks,
  stripSpans,
  stripTicks,
} from "./strip-axis";
import { clockWords, durationWords, exactWords } from "./time-words";

export interface StripLane {
  readonly buckets: readonly StripBucket[];
  readonly endedAt?: string | null;
  readonly id: string;
  readonly label: string;
  readonly lastEventAt?: string | null;
  readonly notKnown?: string | null;
  readonly title?: string;
  readonly to?: string;
}

export type LaneHeight = "subagents" | "sessions";

export type QuietWord = "idle" | "still";

const TOP_PX = 30;
const BASE_PX = 6;
const LABEL_COLUMN = "sm:grid-cols-[13rem_minmax(0,1fr)]";

function barPx(units: number, peak: number): number {
  return peak <= 0 ? BASE_PX : BASE_PX + ((TOP_PX - BASE_PX) * units) / peak;
}

function unitsOf(heightBy: LaneHeight) {
  return heightBy === "subagents"
    ? (bucket: StripBucket) => bucket.subagents
    : (bucket: StripBucket) => Math.max(0, bucket.sessions - 1);
}

function spanWords(span: StripSpan, heightBy: LaneHeight): string {
  const count =
    heightBy === "subagents"
      ? span.units === 0
        ? "no subagents"
        : `${span.units} ${span.units === 1 ? "subagent" : "subagents"}`
      : `${span.units + 1} ${span.units === 0 ? "agent" : "agents"}`;
  return `${clockWords(span.from)} to ${clockWords(span.to)} · ${count}`;
}

function StripRuler({ axis }: { readonly axis: StripAxis }): ReactNode {
  return (
    <div aria-hidden="true" className={`relative h-5 text-xs ${textMutedOnCanvas}`}>
      <span className="absolute left-0 font-semibold">Now</span>
      {stripTicks(axis).map((tick) => (
        <span
          className="absolute -translate-x-1/2 whitespace-nowrap tabular-nums"
          key={tick.at}
          style={{ left: `${tick.left * 100}%` }}
        >
          {clockWords(tick.at)}
        </span>
      ))}
    </div>
  );
}

function QuietLabel({
  axis,
  lane,
  quietWord,
}: {
  readonly axis: StripAxis;
  readonly lane: StripLane;
  readonly quietWord: QuietWord;
}): ReactNode {
  const ended = lane.endedAt === undefined || lane.endedAt === null ? null : lane.endedAt;
  if (ended !== null && Date.parse(ended) <= axis.end) {
    return (
      <span
        className={`absolute top-1/2 left-0 -translate-y-1/2 bg-canvas pr-1 text-xs ${textMutedOnCanvas}`}
        title={exactWords(ended)}
      >
        ended {clockWords(ended)}
      </span>
    );
  }
  const since = quietSince(axis, lane.buckets, lane.lastEventAt ?? null);
  if (since === null) return null;
  return (
    <span
      className={`absolute top-1/2 left-0 -translate-y-1/2 bg-canvas pr-1 text-xs whitespace-nowrap ${quietWord === "still" ? "font-semibold text-attention" : textMutedOnCanvas}`}
      data-quiet-since={new Date(since).toISOString()}
      title={`Nothing since ${exactWords(since)}`}
    >
      {quietWord} for {durationWords(axis.end - since)}
    </span>
  );
}

function LaneBars({
  axis,
  heightBy,
  lane,
  peak,
  quietWord,
}: {
  readonly axis: StripAxis;
  readonly heightBy: LaneHeight;
  readonly lane: StripLane;
  readonly peak: number;
  readonly quietWord: QuietWord;
}): ReactNode {
  if (lane.notKnown !== undefined && lane.notKnown !== null) {
    return (
      <div className={`flex h-8 items-center text-xs ${textMutedOnCanvas}`}>
        Not known: {lane.notKnown}
      </div>
    );
  }
  const spans = stripSpans(axis, lane.buckets, unitsOf(heightBy));
  const marks = stripMarks(axis, lane.buckets);
  return (
    <div className="relative h-8" data-lane-bars={lane.id}>
      <span aria-hidden="true" className="absolute inset-x-0 top-1/2 h-px bg-line" />
      {spans.map((span) => (
        <span
          className="absolute top-1/2 min-w-0.5 -translate-y-1/2 rounded-sm bg-progress"
          data-span-units={span.units}
          key={span.from}
          style={{
            height: `${barPx(span.units, peak)}px`,
            left: `${span.left * 100}%`,
            width: `${span.width * 100}%`,
          }}
          title={spanWords(span, heightBy)}
        />
      ))}
      {marks.map((mark) => (
        <span
          className="absolute top-0 h-full w-0.5 -translate-x-1/2 bg-ink-primary"
          data-compaction-at={new Date(mark.at).toISOString()}
          key={mark.at}
          style={{ left: `${mark.left * 100}%` }}
          title={`${mark.count === 1 ? "Compaction" : `${mark.count} compactions`} near ${clockWords(mark.at)}`}
        />
      ))}
      <QuietLabel axis={axis} lane={lane} quietWord={quietWord} />
    </div>
  );
}

function LaneLabel({ lane }: { readonly lane: StripLane }): ReactNode {
  const name =
    lane.to === undefined ? (
      <span className="block truncate font-medium">{lane.label}</span>
    ) : (
      <Link
        className={`block truncate font-medium underline ${linkText} ${linkHoverText}`}
        to={lane.to}
      >
        {lane.label}
      </Link>
    );
  return (
    <div className="min-w-0 text-sm leading-tight" title={lane.title ?? lane.label}>
      {name}
      {lane.title === undefined ? null : (
        <span className={`block truncate text-xs ${textMutedOnCanvas}`}>{lane.title}</span>
      )}
    </div>
  );
}

export function AgentLanes({
  axis,
  heightBy,
  label,
  lanes,
  quietWord = "idle",
}: {
  readonly axis: StripAxis;
  readonly heightBy: LaneHeight;
  readonly label: string;
  readonly lanes: readonly StripLane[];
  readonly quietWord?: QuietWord;
}): ReactNode {
  const units = unitsOf(heightBy);
  const peak = Math.max(0, ...lanes.flatMap((lane) => lane.buckets.map(units)));
  return (
    <figure aria-label={label} className="m-0 min-w-0">
      <div className={`grid grid-cols-1 gap-x-3 ${LABEL_COLUMN}`}>
        <span aria-hidden="true" className="max-sm:hidden" />
        <StripRuler axis={axis} />
      </div>
      <ol className="m-0 list-none p-0">
        {lanes.map((lane) => (
          <li
            className={`grid grid-cols-1 items-center gap-x-3 border-t border-line py-1 ${LABEL_COLUMN}`}
            data-lane={lane.id}
            key={lane.id}
          >
            <LaneLabel lane={lane} />
            <LaneBars
              axis={axis}
              heightBy={heightBy}
              lane={lane}
              peak={peak}
              quietWord={quietWord}
            />
          </li>
        ))}
      </ol>
    </figure>
  );
}
