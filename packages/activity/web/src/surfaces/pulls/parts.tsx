import { Status } from "@legion/design/forms";
import type { z } from "zod";
import type {
  PullCounts,
  PullEvent,
  PullRow,
  pullDecisionSchema,
  pullsBehindSchema,
} from "../../../../server/surfaces/pulls/contract";
import type { UnitSource } from "./coverage";

type Decision = z.infer<typeof pullDecisionSchema>;
type Tone = "danger" | "attention" | "success";

export const stateLabel: Record<PullRow["state"], string> = {
  open: "Open",
  draft: "Draft",
  merged: "Merged",
  closed: "Closed",
  unknown: "Unknown state",
};
export const unitLabel: Record<keyof PullCounts, string> = {
  reviews: "Reviews",
  decisions: "Decisions",
  attempts: "Attempts",
  requests: "Requests",
  jobs: "Jobs",
  unresolved: "Unresolved",
};
const decisionLabel: Record<Decision, string> = {
  approved: "Approved",
  changes_requested: "Changes requested",
};
const decisionTone: Record<Decision, Tone> = {
  approved: "success",
  changes_requested: "attention",
};
const outcomeLabel: Readonly<Record<string, string>> = {
  ...decisionLabel,
  commented: "Commented",
  dismissed: "Dismissed",
  success: "Succeeded",
  failure: "Failed",
  timed_out: "Timed out",
  cancelled: "Cancelled",
  skipped: "Skipped",
  neutral: "Neutral",
  action_required: "Action required",
  startup_failure: "Startup failure",
  stale: "Stale",
  requested: "Requested",
  queued: "Queued",
  waiting: "Waiting",
  pending: "Pending",
  in_progress: "In progress",
  completed: "Completed",
  enqueued: "Added to the merge queue",
  dequeued: "Removed from the merge queue",
  auto_merge_enabled: "Auto-merge on",
  auto_merge_disabled: "Auto-merge off",
};
const toneText: Record<Tone, string> = {
  danger: "text-danger",
  attention: "text-attention-text",
  success: "text-success",
};
const toneChip: Record<Tone, string> = {
  danger: "border-danger/40 bg-danger/10 text-danger",
  attention: "border-attention/60 bg-attention-tint text-attention-text",
  success: "border-success/40 text-success",
};

export function countText(value: number | null) {
  return value === null ? "Unknown" : value.toLocaleString();
}

export function plural(value: number, one: string, many: string) {
  return `${value.toLocaleString()} ${value === 1 ? one : many}`;
}

/** "a", "a or b", "a, b or c". */
export function orList(words: readonly string[]) {
  const last = words.at(-1);
  return words.length > 1 ? `${words.slice(0, -1).join(", ")} or ${last}` : (last ?? "");
}

/** The warning colours come from the server's finding flag alone; green marks an approval or a success. */
export function eventTone(
  event: Pick<PullEvent, "kind" | "outcome" | "finding">
): Tone | undefined {
  if (event.finding) return event.kind === "decision" ? "attention" : "danger";
  return event.outcome === "approved" || event.outcome === "success" ? "success" : undefined;
}

export function Outcome({ event }: { event: Pick<PullEvent, "kind" | "outcome" | "finding"> }) {
  if (event.outcome === null) return null;
  const tone = eventTone(event);
  const label = Object.hasOwn(outcomeLabel, event.outcome)
    ? outcomeLabel[event.outcome]
    : event.outcome.replaceAll("_", " ");
  return (
    <span
      data-outcome={event.outcome}
      data-tone={tone}
      className={`font-semibold ${tone ? toneText[tone] : "text-text-muted"}`}
    >
      {label}
    </span>
  );
}

export function PullState({ state }: { state: PullRow["state"] }) {
  return (
    <span
      data-state={state}
      className="inline-flex items-center gap-1 whitespace-nowrap font-medium text-text"
    >
      <span aria-hidden="true" className="inline-flex">
        <Status value={{ domain: "pull-request", state }} />
      </span>
      {stateLabel[state]}
    </span>
  );
}

/**
 * The newest decision at the cutoff. A dismissal as the newest decision record, or no review
 * record at all, leaves the decision unknown; reviews with no approval or change request are no
 * decision.
 */
export function PullDecision({ pull }: { pull: Pick<PullRow, "decision" | "changesRequested"> }) {
  const { decision } = pull;
  if (decision === null || decision === "unknown") {
    const none = decision === null && pull.changesRequested !== null;
    return (
      <span data-decision={none ? "none" : "unknown"} className="whitespace-nowrap text-text-muted">
        {none ? "No decision" : "Decision unknown"}
      </span>
    );
  }
  const tone = decisionTone[decision];
  return (
    <span
      data-decision={decision}
      data-tone={tone}
      className={`whitespace-nowrap font-semibold ${toneText[tone]}`}
    >
      {decisionLabel[decision]}
    </span>
  );
}

function Chip({ tone, children }: { tone: Tone; children: string }) {
  return (
    <span
      data-tone={tone}
      className={`inline-flex h-5 shrink-0 items-center whitespace-nowrap rounded-full border px-2 text-xs font-medium ${toneChip[tone]}`}
    >
      {children}
    </span>
  );
}

/**
 * The findings a check-in acts on; positive ones only, so a quiet pull request reads as one word.
 * A signal whose source has no record in the whole selection cannot make a row unknown: the
 * sentence above the table already says it.
 */
export function Attention({ pull, absent }: { pull: PullRow; absent: ReadonlySet<UnitSource> }) {
  const signals = [
    [
      "changesRequested",
      pull.changesRequested,
      "change request",
      "change requests",
      "attention",
      "reviews",
    ],
    ["failedJobs", pull.failedJobs, "failed job", "failed jobs", "danger", "jobs"],
    [
      "requests",
      pull.counts.requests,
      "unstarted request",
      "unstarted requests",
      "attention",
      "attempts",
    ],
  ] as const;
  const shown = signals.filter(([, value]) => value !== null && value > 0);
  const known = signals.every(([, value, , , , source]) => value !== null || absent.has(source));
  return (
    <div
      className="flex flex-wrap items-center gap-1"
      data-unit="attention"
      data-quiet={shown.length === 0 && known ? "" : undefined}
      data-count={shown.length === 0 && !known ? "unknown" : undefined}
    >
      {shown.map(([signal, value, one, many, tone]) => (
        <span key={signal} className="inline-flex" data-signal={signal} data-value={value}>
          <Chip tone={tone}>{plural(value ?? 0, one, many)}</Chip>
        </span>
      ))}
      {shown.length === 0 && known && <span className="text-xs text-text-muted">None</span>}
      {shown.length === 0 && !known && <Dash />}
    </div>
  );
}

function Dash() {
  return (
    <span className="text-text-muted">
      <span aria-hidden="true">—</span>
      <span className="sr-only">Unknown</span>
    </span>
  );
}

/** A count in the list: a dash where the pull request has no record of that kind, never 0. */
export function UnitCount({ unit, value }: { unit: keyof PullCounts; value: number | null }) {
  return (
    <span data-unit={unit} data-count={value ?? "unknown"}>
      {value === null ? <Dash /> : value.toLocaleString()}
    </span>
  );
}

const recordNote: Record<PullRow["record"], string | undefined> = {
  loaded: undefined,
  not_loaded: "Not loaded yet",
  none: "No GitHub record in the store",
};

/** Says that a credited pull request's GitHub records are not loaded yet, or that the store has none. */
export function RecordNote({ record }: { record: PullRow["record"] }) {
  const note = recordNote[record];
  return note === undefined ? null : <span data-record={record}>{note}</span>;
}

/** The edge colour of a row: only an open or draft pull request can still need action. */
export function edgeTone(
  pull: Pick<PullRow, "state" | "failedJobs" | "changesRequested" | "counts">
): "danger" | "attention" | undefined {
  if (pull.state !== "open" && pull.state !== "draft") return undefined;
  if (pull.failedJobs) return "danger";
  return pull.changesRequested || pull.counts.requests ? "attention" : undefined;
}

const dayFormat = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});
const minuteFormat = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
const secondFormat = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});

/**
 * A UTC time as its day, its minute, and its full clock. Milliseconds show in the full clock only
 * when present: a receipt time and a cutoff can differ by less than a second.
 */
export function utcParts(value: string) {
  const time = Date.parse(value);
  const millis = time % 1000;
  return {
    day: dayFormat.format(time),
    minute: minuteFormat.format(time),
    clock: `${secondFormat.format(time)}${millis ? `.${String(millis).padStart(3, "0")}` : ""}`,
  };
}

const longDayFormat = new Intl.DateTimeFormat("en-GB", {
  month: "long",
  day: "numeric",
  timeZone: "UTC",
});

/** Names an earlier cutoff to the minute, for a view that hides the cutoff control; nothing at the latest. */
export function CutoffLine({ cutoff }: { cutoff: string | undefined }) {
  if (cutoff === undefined) return null;
  const { day, minute, clock } = utcParts(cutoff);
  return (
    <span data-cutoff={cutoff}>
      Cutoff at{" "}
      <time dateTime={cutoff} title={`${day}, ${clock} UTC`}>
        {longDayFormat.format(Date.parse(cutoff))}, {minute}
      </time>{" "}
      UTC
    </span>
  );
}

export function UtcTime({ value, seconds = false }: { value: string; seconds?: boolean }) {
  const { day, minute, clock } = utcParts(value);
  return (
    <time
      dateTime={value}
      title={`${day}, ${clock} UTC`}
      className="whitespace-nowrap tabular-nums"
    >
      {day}, {seconds ? clock : minute} UTC
    </time>
  );
}

/** Says that a row's counts come from before its last change; nothing for a row that is current. */
export function BehindNote({ behind }: { behind: boolean }) {
  return behind ? <span data-row-behind="">Counts are older than its last change</span> : null;
}

/** Says in an opened pull request's header that it changed after its rows were prepared. */
export function BehindSince({ since }: { since: string }) {
  const { day, minute, clock } = utcParts(since);
  return (
    <span data-behind-since={since}>
      Changed since{" "}
      <time dateTime={since} title={`${day}, ${clock} UTC`}>
        {minute}
      </time>{" "}
      UTC, updated soon
    </span>
  );
}

/**
 * Pull requests in the selection whose kept rows are older than their newest change: the refresh
 * keeps them as prepared and the next wait updates them first. Nothing when none are behind.
 */
export function BehindLine({ behind }: { behind: z.infer<typeof pullsBehindSchema> | null }) {
  if (behind === null) return null;
  const { day, minute, clock } = utcParts(behind.since);
  const one = behind.count === 1;
  return (
    <span data-behind={behind.count} data-since={behind.since}>
      {plural(behind.count, "pull request", "pull requests")} changed since{" "}
      <time dateTime={behind.since} title={`${day}, ${clock} UTC`}>
        {minute}
      </time>{" "}
      UTC and {one ? "is" : "are"} updated soon.
    </span>
  );
}
