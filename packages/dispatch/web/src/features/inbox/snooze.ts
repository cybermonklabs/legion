import type { InboxRow } from "@legion/contracts";

const HOUR_MS = 60 * 60 * 1000;

const LATER_TODAY_MS = 3 * HOUR_MS;

const RETURN_HOUR = 9;

export const SNOOZE_INDEFINITE = "9999-12-31T00:00:00.000Z";

const INDEFINITE_AT = Date.parse(SNOOZE_INDEFINITE);

export interface SnoozePreset {
  readonly id: string;
  readonly label: string;
  readonly until: (now: Date) => string;
}

function returnMorning(from: Date, days: number): string {
  const at = new Date(from);
  at.setDate(at.getDate() + days);
  at.setHours(RETURN_HOUR, 0, 0, 0);
  return at.toISOString();
}

function daysToNextMonday(from: Date): number {
  return 7 - ((from.getDay() + 6) % 7);
}

function endOfLocalDay(from: Date): Date {
  const at = new Date(from);
  at.setHours(23, 59, 59, 999);
  return at;
}

const CLAMP_FLOOR_MS = 5 * 1000;

function laterToday(now: Date): string {
  const inThreeHours = new Date(now.getTime() + LATER_TODAY_MS);
  const lastInstant = endOfLocalDay(now);
  if (inThreeHours <= lastInstant) return inThreeHours.toISOString();
  return lastInstant.getTime() - now.getTime() >= CLAMP_FLOOR_MS
    ? lastInstant.toISOString()
    : returnMorning(now, 1);
}

export const SNOOZE_PRESETS: readonly SnoozePreset[] = [
  {
    id: "later-today",
    label: "Later today",
    until: laterToday,
  },
  { id: "tomorrow", label: "Tomorrow", until: (now) => returnMorning(now, 1) },
  {
    id: "next-week",
    label: "Next week",
    until: (now) => returnMorning(now, daysToNextMonday(now)),
  },
  { id: "indefinite", label: "Until I clear it", until: () => SNOOZE_INDEFINITE },
];

export function isSnoozed(
  row: Partial<Pick<InboxRow, "snoozed_until">>,
  now: number = Date.now()
): boolean {
  const until = row.snoozed_until;
  if (until === null || until === undefined) return false;
  const at = Date.parse(until);
  return !Number.isNaN(at) && at > now;
}

export function isIndefinite(snoozedUntil: string): boolean {
  const at = Date.parse(snoozedUntil);
  return !Number.isNaN(at) && at >= INDEFINITE_AT;
}
