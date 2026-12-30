import type {
  CheckinChange,
  PullHold,
} from "../../../../server/surfaces/overview/checkin/contract";
import { laggingHost } from "../../../../server/surfaces/overview/figures";
import type { Coverage } from "../../../../shared/contract";
import type { ChangeLink } from "../change-effect/link";

const sentence = /(?<=[.!?])\s+(?=[A-Z0-9])/;

/**
 * The gap sentences of the page's partial claims, each once and in page order. A sentence that an
 * unknown figure already gives as its reason, where it stands, is left out.
 */
export function pageGaps(claims: readonly Coverage[]) {
  const said = new Set(
    claims.flatMap(({ state, detail }) =>
      state === "unknown" && detail ? detail.split(sentence) : []
    )
  );
  const gaps: string[] = [];
  for (const { state, detail } of claims)
    if (state === "partial" && detail)
      for (const text of detail.split(sentence))
        if (!said.has(text) && !gaps.includes(text)) gaps.push(text);
  return gaps;
}

/**
 * The sentences of one partial claim's gap that the page's line of gaps does not already carry,
 * for a figure that states its own gap in its own card. A sentence the line gives stays there:
 * one figure, one place.
 */
export function unsaidGaps(claim: Coverage, said: readonly string[]): string[] {
  if (claim.state !== "partial" || claim.detail === null) return [];
  return claim.detail.split(sentence).filter((text) => !said.includes(text));
}

/** A host whose transcript receipt is not complete, with its read time and the receipt's detail. */
export type HostRead = { host: string; through: string | null; detail: string | null };

/**
 * The hosts whose agent records can hide work, as `laggingHost` decides for the server too, in two
 * groups: a host read through a time at or after the checkpoint, or not read at all, can hide work
 * that the lists start from and comes first; a host whose records end before the checkpoint is
 * listed apart, since it may have stopped running.
 */
export function laggingHosts(coverage: readonly Coverage[], checkpoint: string) {
  const start = Date.parse(checkpoint);
  const recent: HostRead[] = [];
  const older: HostRead[] = [];
  for (const { host, through, detail } of coverage.filter(laggingHost)) {
    const at = through === null ? null : Date.parse(through);
    (at === null || at >= start ? recent : older).push({ host, through, detail });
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

/** How long a hold has held at the cutoff, such as "for 2 min", "for 5 h" or "for 3 days". */
export function holdAge(ms: number) {
  const minutes = Math.floor(Math.max(0, ms) / 60_000);
  if (minutes < 1) return "for under 1 min";
  if (minutes < 60) return `for ${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `for ${hours} h`;
  return `for ${Math.floor(hours / 24)} days`;
}

/**
 * The one hold record as the Overview shows it. Every field comes from the same record, so a row
 * never shows one record's reason with another record's time or link. The age runs from the
 * record's own time, or from its receipt when the record has no time, to the cutoff.
 */
export function holdView(hold: PullHold, cutoff: string) {
  const at = hold.at ?? hold.receivedAt;
  return {
    ...holdSources[hold.kind],
    reason:
      hold.outcome === null ? hold.label : `${hold.label} (${hold.outcome.replaceAll("_", " ")})`,
    at,
    timeKind: hold.at === null ? ("received" as const) : ("recorded" as const),
    age: holdAge(Date.parse(cutoff) - Date.parse(at)),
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

const utcDay = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC",
  month: "short",
  day: "numeric",
});
const utcDate = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC",
  month: "short",
  day: "numeric",
  year: "numeric",
});

/** A UTC time to the minute without its zone, such as "23 Dec 21:00". */
export function formatUtcTime(at: string) {
  const ms = Date.parse(at);
  return `${utcDay.format(ms)} ${new Date(ms).toISOString().slice(11, 16)}`;
}

/** A UTC time to the minute, such as "23 Dec 21:00 UTC". */
export function formatUtc(at: string) {
  return `${formatUtcTime(at)} UTC`;
}

/** A UTC time to the second, for the title of a time element. */
export function formatUtcFull(at: string) {
  const ms = Date.parse(at);
  return `${utcDay.format(ms)} ${new Date(ms).toISOString().slice(11, 19)} UTC`;
}

export function formatUtcDate(at: string) {
  return utcDate.format(Date.parse(at));
}

/** An issue's forecast range as UTC dates, one date when both ends fall on the same day. */
export function rangeText(range: { from: string; to: string }) {
  const from = formatUtcDate(range.from);
  const to = formatUtcDate(range.to);
  return from === to ? from : `${from} – ${to}`;
}
