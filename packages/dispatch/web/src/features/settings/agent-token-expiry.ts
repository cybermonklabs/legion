import type { RelativeTimeForm } from "../../components/list/relative-time";

const DAY_MS = 24 * 60 * 60 * 1000;

const WARNING_MS = 7 * DAY_MS;

const LONGEST_DAYS = 366;

const LATEST_MARGIN_MS = 60 * 1000;

function latestExpiry(now: number): number {
  return now + LONGEST_DAYS * DAY_MS - LATEST_MARGIN_MS;
}

export function readExpiry(expiresAt: string | undefined): Date | undefined {
  if (typeof expiresAt !== "string") return undefined;
  const at = new Date(expiresAt);
  return Number.isFinite(at.getTime()) ? at : undefined;
}

type ExpiryState = "expired" | "soon" | "later";

export function expiryState(expiresAt: string | undefined, now: number): ExpiryState {
  const at = readExpiry(expiresAt);
  if (at === undefined) return "later";
  const left = at.getTime() - now;
  if (left <= 0) return "expired";
  return left <= WARNING_MS ? "soon" : "later";
}

const dateWithYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "short",
  year: "numeric",
});
const dateWithoutYear = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });

const daysLeft = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const daysLeftShort = new Intl.RelativeTimeFormat(undefined, { numeric: "auto", style: "narrow" });

export function fullDate(at: Date): string {
  return dateWithYear.format(at);
}

export function shortDate(at: Date): string {
  return dateWithoutYear.format(at);
}

export function daysLeftLabel(at: Date, now: number, form: RelativeTimeForm = "long"): string {
  const from = new Date(now);
  const days = Math.round(
    (Date.UTC(at.getFullYear(), at.getMonth(), at.getDate()) -
      Date.UTC(from.getFullYear(), from.getMonth(), from.getDate())) /
      DAY_MS
  );
  return (form === "short" ? daysLeftShort : daysLeft).format(days, "day");
}

export type ExpiryChoice = "7" | "30" | "90" | "366" | "date";

export const EXPIRY_CHOICES: readonly { readonly id: ExpiryChoice; readonly label: string }[] = [
  { id: "7", label: "7 days" },
  { id: "30", label: "30 days" },
  { id: "90", label: "90 days" },
  { id: "366", label: "366 days" },
  { id: "date", label: "A date…" },
];

export const DEFAULT_EXPIRY: ExpiryChoice = "90";

function dateInputValue(at: Date): string {
  const month = String(at.getMonth() + 1).padStart(2, "0");
  const day = String(at.getDate()).padStart(2, "0");
  return `${at.getFullYear()}-${month}-${day}`;
}

function daysAfter(now: number, days: number): Date {
  const at = new Date(now);
  at.setDate(at.getDate() + days);
  return at;
}

function lastDate(now: number): Date {
  return new Date(Math.min(daysAfter(now, LONGEST_DAYS).getTime(), latestExpiry(now)));
}

export function expiryDateRange(now: number): { readonly max: string; readonly min: string } {
  return {
    max: dateInputValue(lastDate(now)),
    min: dateInputValue(daysAfter(now, 1)),
  };
}

export function dateOutOfRange(now: number): string {
  return `Choose a date from ${fullDate(daysAfter(now, 1))} to ${fullDate(lastDate(now))}.`;
}

export function expiryOf(choice: ExpiryChoice, date: string, now: number): Date | undefined {
  if (choice !== "date")
    return new Date(Math.min(now + Number(choice) * DAY_MS, latestExpiry(now)));
  const { max, min } = expiryDateRange(now);
  const parts = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date);
  if (parts === null || date < min || date > max) return undefined;
  const at = new Date(now);
  at.setFullYear(Number(parts[1]), Number(parts[2]) - 1, Number(parts[3]));
  return new Date(Math.min(at.getTime(), latestExpiry(now)));
}
