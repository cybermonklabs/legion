import type {
  Checkin,
  CheckinChange,
  PullHold,
} from "../../../../server/surfaces/overview/checkin/contract";
import type { Coverage, Receipt } from "../../../../shared/contract";
import type { ChangeLink } from "../change-effect/link";

/**
 * The time through which the check-in lists are true: the earlier of the event cutoff and the
 * receipt cutoff. When the latest refresh failed, the read model is older than the reader's clock,
 * so the page says that later changes are missing instead of letting an empty list read as none.
 */
export function listsThrough(
  checkin: Pick<Checkin, "asOf" | "observedAt">,
  receipt: Pick<Receipt, "refreshError">
) {
  const event = Date.parse(checkin.asOf);
  const received = Date.parse(checkin.observedAt);
  return {
    at: event <= received ? checkin.asOf : checkin.observedAt,
    refreshFailed: receipt.refreshError !== null,
  };
}

type HostRead = { host: string; through: string | null };

/**
 * The hosts whose agent records stop before the cutoff. A host read through a time inside the
 * window, or not read at all, can hide work in the window and comes first; a host whose records
 * end before the window started is listed apart, since it may have stopped running.
 */
export function laggingHosts(coverage: readonly Coverage[], from: string, cutoff: string) {
  const start = Date.parse(from);
  const end = Date.parse(cutoff);
  const recent: HostRead[] = [];
  const older: HostRead[] = [];
  for (const { source, host, through } of coverage) {
    if (source !== "transcripts" || host === null) continue;
    const at = through === null ? null : Date.parse(through);
    if (at !== null && at >= end) continue;
    (at === null || at >= start ? recent : older).push({ host, through });
  }
  return { recent, older };
}

/** The source and heading the Overview shows for each kind of hold record. */
export const holdSources = {
  check: { source: "GitHub check run", heading: "Failing check" },
  review: { source: "GitHub review", heading: "Changes requested" },
  queue: { source: "GitHub pull request event", heading: "Merge stopped" },
  dependency: { source: "Dispatch issue", heading: "Open prerequisite" },
} satisfies Record<PullHold["kind"], { source: string; heading: string }>;

function formatAge(ms: number) {
  const minutes = Math.floor(Math.max(0, ms) / 60_000);
  if (minutes < 1) return "under 1 min";
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `${hours} h ${minutes % 60} min`;
  return `${Math.floor(hours / 24)} d ${hours % 24} h`;
}

/**
 * The one hold record as the Overview shows it. Every field comes from the same record, so a row
 * never shows one record's reason with another record's time or link. The age runs from the
 * record's own time, or from its receipt when the record has no time.
 */
export function holdView(hold: PullHold, cutoff: string) {
  const at = hold.at ?? hold.receivedAt;
  return {
    ...holdSources[hold.kind],
    reason:
      hold.outcome === null ? hold.label : `${hold.label} (${hold.outcome.replaceAll("_", " ")})`,
    at,
    timeKind: hold.at === null ? ("received" as const) : ("recorded" as const),
    age: `${formatAge(Date.parse(cutoff) - Date.parse(at))} before the cutoff`,
    href: hold.href,
  };
}

export function changeLink({ at, deployment }: CheckinChange): ChangeLink | null {
  if (!deployment?.repository) return null;
  return {
    repository: deployment.repository,
    changeKind: "deploy",
    changeAt: at,
    ...(deployment.number === null ? {} : { number: deployment.number }),
    ...(deployment.revision === null ? {} : { revision: deployment.revision }),
  };
}

const changeLabels: Record<string, string> = {
  "comment.created": "Comment",
  "comment.edited": "Comment edited",
  "comment.deleted": "Comment deleted",
  "ask.opened": "Ask opened",
  "ask.edited": "Ask edited",
  "ask.asked_of": "Ask sent to a person",
  "ask.answered": "Ask answered",
  "ask.handed_back": "Ask handed back",
  "ask.resolved": "Ask resolved",
  "artifact.created": "Document created",
  "artifact.approved": "Document approved",
  "artifact.changes_requested": "Changes requested on document",
  "issue.created": "Issue created",
  "issue.updated": "Issue updated",
  "issue.closed": "Issue closed",
  "issue.claimed": "Issue claimed",
  "issue.released": "Claim released",
  "issue.pull_request_attribution_changed": "Pull request credit changed",
  "issue.deployed": "Deployment recorded",
  "deploy.recorded": "Deployment recorded",
  "pull.opened": "Pull request opened",
  "pull.reopened": "Pull request reopened",
  "pull.closed": "Pull request closed without merge",
  "pull.merged": "Pull request merged",
};

export function changeLabel(kind: string) {
  return changeLabels[kind] ?? kind.replaceAll(/[_.]/g, " ");
}

export function checkpointFromInput(input: string): string | null {
  const local = input.match(/^(\d{4}-\d\d-\d\dT\d\d:\d\d)(?::(\d\d)(?:\.(\d{1,3}))?)?$/);
  if (!local) return null;
  const candidate = `${local[1]}:${local[2] ?? "00"}.${(local[3] ?? "").padEnd(3, "0")}Z`;
  const ms = Date.parse(candidate);
  return Number.isFinite(ms) && new Date(ms).toISOString() === candidate ? candidate : null;
}

const utcDateTime = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC",
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});
const utcDate = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC",
  month: "short",
  day: "numeric",
  year: "numeric",
});

export function formatUtc(at: string) {
  return `${utcDateTime.format(Date.parse(at))} UTC`;
}

export function formatUtcDate(at: string) {
  return utcDate.format(Date.parse(at));
}
