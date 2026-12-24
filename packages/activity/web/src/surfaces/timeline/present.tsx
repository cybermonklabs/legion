import type { Coverage } from "../../../../shared/contract";
import type { Summary, TimeParts } from "../../../../shared/timeline";

const utc = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const count = new Intl.NumberFormat();
const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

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

export function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimal.format(ms / 3_600_000)} h`;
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
  return incomplete && parts.work === 0 ? "Unknown" : hours(parts.work);
}

export function classifiedWaitingLabel(
  { timeByPart, partialWorkSessions }: Summary["totals"],
  coverage: readonly Coverage[]
) {
  if (timeByPart === null) return "Unknown";
  const incomplete =
    partialWorkSessions > 0 ||
    timeByPart.unknown > 0 ||
    coverage.some((item) => item.source === "intervals" && item.state !== "complete");
  const { waiting } = timeByPart;
  if (incomplete && waiting === 0) return "Unknown";
  return incomplete ? `${hours(waiting)} recorded` : hours(waiting);
}

export function unknownTimeLabel(parts: TimeParts | null) {
  return parts !== null && parts.unknown > 0
    ? `${hours(parts.unknown)} with unknown classification`
    : null;
}

export function workCoverageLabel(partial: number, sessions?: number, through?: string | null) {
  if (partial === 0) return null;
  const affected =
    sessions !== undefined && partial < sessions
      ? `${count.format(partial)} of ${countLabel(sessions, "session")}`
      : countLabel(partial, "session");
  const cutoff = through ? ` · measured through ${stamp(through)} UTC` : "";
  return `${affected} with incomplete work coverage${cutoff}`;
}
