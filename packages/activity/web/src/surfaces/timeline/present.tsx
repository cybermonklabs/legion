import {
  type Receipt,
  workComparisonSource,
  workNotMeasuredSource,
  workRemeasurementSource,
} from "../../../../shared/contract";
import type { Summary, TimeParts } from "../../../../shared/timeline";
import { cellHours, hours } from "../../format-hours";

export { cellHours, hours } from "../../format-hours";

const utc = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const count = new Intl.NumberFormat();
const compact = new Intl.NumberFormat(undefined, { notation: "compact" });

export function stamp(value: string | number) {
  return utc.format(typeof value === "string" ? Date.parse(value) : value);
}

export function countLabel(value: number, singular: string) {
  return `${count.format(value)} ${singular}${value === 1 ? "" : "s"}`;
}

export function words(value: string) {
  return value
    .replace(/^pull\./, "pull request ")
    .replace(/[._-]+/g, " ")
    .replace(/^./, (first) => first.toUpperCase());
}

/**
 * The words for one piece of a link's evidence. `other` is a kind the store gave that this version
 * of the page does not name, so it says so instead of printing the word itself.
 */
export function linkEvidence(value: string) {
  return value === "other" ? "Another kind" : words(value);
}

/** The exact hours behind a cell value that `cellHours` rounded, for its title; else undefined. */
export function roundedHoursTitle(ms: number) {
  const exact = hours(ms);
  return cellHours(ms) === exact ? undefined : exact;
}

/** A part of a count for a narrow table cell, "1.2K/2.7K": from 1,000 a count takes compact form. */
export function cellCount(part: number, whole: number) {
  return `${compact.format(part)}/${compact.format(whole)}`;
}

export function measured(timeByState: Record<string, number> | null) {
  return timeByState === null
    ? null
    : Object.values(timeByState).reduce((total, part) => total + part, 0);
}

export function activeEffortLabel(parts: TimeParts | null, partialWorkSessions: number) {
  if (parts === null) return "Unknown";
  const incomplete = partialWorkSessions > 0 || parts.unknown > 0;
  if (incomplete && parts.work === 0) return "Unknown";
  return incomplete ? `${hours(parts.work)} recorded` : hours(parts.work);
}

/** The hours alone, for a table cell whose own coverage line already says the time is partial. */
export function rowEffortLabel(parts: TimeParts | null, partialWorkSessions: number) {
  if (parts === null) return "Unknown";
  const incomplete = partialWorkSessions > 0 || parts.unknown > 0;
  return incomplete && parts.work === 0 ? "Unknown" : cellHours(parts.work);
}

/**
 * Waiting time is incomplete for the same sessions as work time: a session waiting for the
 * classifier has no certified time, so `partialWorkSessions` counts it. The import's lag alone,
 * which makes a host's receipt partial, marks no waiting time.
 */
export function classifiedWaitingLabel({ timeByPart, partialWorkSessions }: Summary["totals"]) {
  if (timeByPart === null) return "Unknown";
  const incomplete = partialWorkSessions > 0 || timeByPart.unknown > 0;
  const { waiting } = timeByPart;
  if (incomplete && waiting === 0) return "Unknown";
  return incomplete ? `${hours(waiting)} recorded` : hours(waiting);
}

export function unknownTimeLabel(parts: TimeParts | null) {
  return parts !== null && parts.unknown > 0
    ? `${hours(parts.unknown)} with unknown classification`
    : null;
}

/** How many sessions may miss work in the window. The import's lag is not part of it. */
export function workCoverageLabel(partial: number, sessions?: number) {
  if (partial === 0) return null;
  const affected =
    sessions !== undefined && partial < sessions
      ? `${count.format(partial)} of ${countLabel(sessions, "session")}`
      : countLabel(partial, "session");
  return `${affected} with incomplete work coverage`;
}

/**
 * The import's lag, stated once for the page: activity is measured only through `through`, which
 * is earlier than the window's end. It marks no session; a session is incomplete only when its own
 * work in the window may be missing.
 */
export function measuredThroughLabel(through: string | null | undefined, windowTo: string) {
  return through && Date.parse(through) < Date.parse(windowTo)
    ? `measured through ${stamp(through)} UTC`
    : null;
}

function workLoss(detail: string) {
  const sentenceEnd = detail.indexOf(". ");
  const first = sentenceEnd === -1 ? detail : detail.slice(0, sentenceEnd + 1);
  const rest = sentenceEnd === -1 ? "" : detail.slice(sentenceEnd + 2);
  const [, project, day, amount, days] =
    /^Working hours in (\S+)(?: for (.+?) \(UTC\))? fell by (.+?)(?: across (\d+) closed UTC days)? since the last update\.$/.exec(
      first
    ) ?? [];
  if (!project || !amount) return { alarm: first, details: rest };

  const comparison = "The app counts sessions that both updates hold.";
  const evidence = rest.replace("The comparison uses sessions in both updates.", "").trim();
  const when = day ? ` for ${day}` : "";
  const shorter = amount.replace(/ hours?$/, " h");
  return {
    alarm: `${project}'s hours${when} fell by ${shorter} since the last update.${day ? ` ${comparison}` : ""}`,
    details: [days && `The decrease covers ${days} closed UTC days. ${comparison}`, evidence]
      .filter(Boolean)
      .join(" "),
  };
}

/** Places the scoped work notices in the Timeline coverage panel. */
export function timelineCoverage(receipt: Receipt, totals: Summary["totals"]) {
  const detail = (source: string) =>
    receipt.coverage.find((item) => item.source === source)?.detail;
  const comparison = detail(workComparisonSource);
  const loss = comparison ? workLoss(comparison) : null;
  return {
    alarm: loss?.alarm,
    notices: [
      detail(workRemeasurementSource),
      workCoverageLabel(totals.partialWorkSessions, totals.sessions),
      detail(workNotMeasuredSource),
      unknownTimeLabel(totals.timeByPart),
      loss?.details,
    ].filter((notice): notice is string => Boolean(notice)),
    receipt: {
      ...receipt,
      coverage: receipt.coverage.filter(
        ({ source }) =>
          source !== workComparisonSource &&
          source !== workRemeasurementSource &&
          source !== workNotMeasuredSource
      ),
    },
  };
}

export function ActiveEffort({
  receipt,
  totals,
  coverageId,
  onOpenCoverage,
}: {
  receipt: Receipt;
  totals: Summary["totals"];
  coverageId?: string;
  onOpenCoverage: () => void;
}) {
  const through = measuredThroughLabel(totals.activityThrough, receipt.window.to);
  const unmeasured = receipt.coverage.find(
    ({ source }) => source === workNotMeasuredSource
  )?.detail;
  const notCounted = /^([\d,]+ sessions?) (?:is|are) not measured yet and not counted\.$/.exec(
    unmeasured ?? ""
  )?.[1];
  return (
    <span>
      Active effort: {activeEffortLabel(totals.timeByPart, totals.partialWorkSessions)}
      {through && <small className="work-coverage-note"> · {through}</small>}
      {notCounted && (
        <button
          type="button"
          className="text-link work-coverage-link"
          aria-controls={coverageId}
          onClick={onOpenCoverage}
        >
          {notCounted} not counted yet
        </button>
      )}
    </span>
  );
}
