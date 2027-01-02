import type { IssueCheckIn } from "../../../api/client";

export type CheckInHours = IssueCheckIn["interval_hours"];

export const DEFAULT_PROMPT =
  "What merged or reached production since the last check-in? Give links. How did the critical path move? What stands in the way of the next step, and what do you do about it? What do you need, and from whom?";

export const STANDARD_FORM_NOTE =
  "Left empty, the agent fills in the standard report form. Your own words come above the form.";

export function ownPrompt(stored: string): string {
  const trimmed = stored.trim();
  return trimmed === DEFAULT_PROMPT ? "" : trimmed;
}

export const NEW_CHECK_IN_HOURS = 2;

export const MORE_HOURS = [1, 2, 4, 24] as const;

export function scheduleWords(hours: number): string {
  if (hours === 1) return "Every hour";
  return hours === 24 ? "Every day" : `Every ${hours} hours`;
}

export function scheduleHoursFor(current: CheckInHours): readonly CheckInHours[] {
  const usual: readonly CheckInHours[] = MORE_HOURS;
  return usual.includes(current) ? usual : [...usual, current].sort((one, other) => one - other);
}

function dayOf(at: number, timeZone: string | undefined): string {
  return new Intl.DateTimeFormat("en-CA", {
    day: "2-digit",
    month: "2-digit",
    timeZone,
    year: "numeric",
  }).format(at);
}

const DAY_MS = 24 * 60 * 60 * 1000;

function whenWords(at: number, now: number, timeZone: string | undefined, zone: boolean): string {
  const time = new Intl.DateTimeFormat("en-GB", {
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    timeZone,
    ...(zone ? { timeZoneName: "short" } : {}),
  }).format(at);
  const day = dayOf(at, timeZone);
  if (day === dayOf(now, timeZone)) return `at ${time}`;
  if (day === dayOf(now + DAY_MS, timeZone)) return `tomorrow at ${time}`;
  if (day === dayOf(now - DAY_MS, timeZone)) return `yesterday at ${time}`;
  const date = new Intl.DateTimeFormat("en-GB", {
    day: "numeric",
    month: "short",
    timeZone,
    weekday: "short",
  }).format(at);
  return `${date.replace(",", "")} at ${time}`;
}

export function footWords(
  checkIn: {
    readonly interval_hours: number;
    readonly next_due_at: string | null;
    readonly state: string;
  },
  now: number,
  timeZone?: string,
  zone = false
): string {
  const every = scheduleWords(checkIn.interval_hours).toLowerCase();
  if (checkIn.state === "paused") return `Check-in paused, ${every}`;
  if (checkIn.next_due_at === null) return `Check-in ${every}, stopped while the issue is closed`;
  const at = Date.parse(checkIn.next_due_at);
  const when = whenWords(at, now, timeZone, zone);
  return at < now ? `Check-in due ${when}, then ${every}` : `Next check-in ${when}, then ${every}`;
}

/** How long until `span` ms have passed, in a few letters: "40 min", "3 h", "2 d". */
function shortSpan(span: number): string {
  const minutes = Math.max(1, Math.round(span / 60_000));
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.round(minutes / 60);
  return hours < 48 ? `${hours} h` : `${Math.round(hours / 24)} d`;
}

/** The check-in's next time from now, for the pane's head ("Next check-in in 3 h"); its clock time
 *  and schedule are `footWords`. */
export function nextCheckInWords(
  checkIn: { readonly next_due_at: string | null; readonly state: string },
  now: number
): string {
  if (checkIn.state === "paused") return "Check-in paused";
  if (checkIn.next_due_at === null) return "Check-in stopped while the issue is closed";
  const at = Date.parse(checkIn.next_due_at);
  return at < now
    ? `Check-in due ${shortSpan(now - at)} ago`
    : `Next check-in in ${shortSpan(at - now)}`;
}

export function checkInGroupWords(count: number, unanswered: boolean): string {
  if (count === 1) return "Check-in ·";
  return unanswered ? `${count} check-ins, no answer for` : `${count} check-ins ·`;
}

const DURATION_UNITS = [
  ["day", 24 * 60 * 60 * 1000],
  ["hour", 60 * 60 * 1000],
  ["minute", 60 * 1000],
] as const;

export function durationWords(elapsedMs: number): string {
  for (const [unit, size] of DURATION_UNITS) {
    if (elapsedMs >= size) {
      const count = Math.floor(elapsedMs / size);
      return new Intl.NumberFormat(undefined, { style: "unit", unit, unitDisplay: "long" }).format(
        count
      );
    }
  }
  return "under a minute";
}
