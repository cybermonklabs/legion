import type { RelativeTimeForm } from "../../components/list/relative-time";

/**
 * A personal token's expiry as Settings, "Agent tokens", says it: a date, in the warning colour
 * with the days left from 7 days before it, and "Expired" past it; and the expiries the New token
 * dialog offers.
 */

const DAY_MS = 24 * 60 * 60 * 1000;

/** How long before its expiry a token's expiry shows as a warning: 7 days, the window in which
 *  the `dispatch` command warns the agent that holds the token. */
const WARNING_MS = 7 * DAY_MS;

/** The longest a token may live: a mint that names an expiry more than 366 days after the
 *  database's now() is refused (400 AGENT_TOKEN_INPUT). */
const LONGEST_DAYS = 366;

/** How far inside that bound the dialog holds the latest expiry it sends. The server measures
 *  366 days from its database's clock, and this page from the reader's, so a reader's clock a few
 *  seconds ahead would have every "366 days" mint refused; a minute keeps the date the dialog
 *  shows and leaves that much skew room. */
const LATEST_MARGIN_MS = 60 * 1000;

/** The latest expiry the dialog sends for a token minted at `now`. */
function latestExpiry(now: number): number {
  return now + LONGEST_DAYS * DAY_MS - LATEST_MARGIN_MS;
}

/**
 * A token's `expires_at` as a time, or undefined where it does not read as a finite one. A
 * Dispatch without token expiry lists its tokens with no `expires_at`, and a tab holding this
 * build reads such a list during a rolling deploy or after a rollback. Every date, days-left count
 * and warning the page draws for a token's expiry reads it through this, `expiryState` included,
 * so none of them is drawn for an expiry it cannot read: the date formats throw on an invalid
 * date. A lost mint's replacement (`replaceLost`) draws nothing and sends the listed `expires_at`
 * to the new mint as it is, where an absent one leaves `expires_at` out of the mint's body.
 */
export function readExpiry(expiresAt: string | undefined): Date | undefined {
  if (typeof expiresAt !== "string") return undefined;
  const at = new Date(expiresAt);
  return Number.isFinite(at.getTime()) ? at : undefined;
}

/** Where a token stands against its expiry at `now`: past it, within the warning window, or
 *  before that. An expiry this build cannot read (`readExpiry`) is read as one still far off. */
type ExpiryState = "expired" | "soon" | "later";

export function expiryState(expiresAt: string | undefined, now: number): ExpiryState {
  const at = readExpiry(expiresAt);
  if (at === undefined) return "later";
  const left = at.getTime() - now;
  if (left <= 0) return "expired";
  return left <= WARNING_MS ? "soon" : "later";
}

/** A date with its year (`28 Feb 2027`) and without it (`11 Jan`), in the reader's locale. The
 *  date without its year shows only on a live token's card, and there only from 8 days ahead,
 *  where the warning does not name the days left: a live token expires within 366 days of now, so
 *  its day and month name one date. An ended card names no date (`CardFacts`). */
const dateWithYear = new Intl.DateTimeFormat(undefined, {
  day: "numeric",
  month: "short",
  year: "numeric",
});
const dateWithoutYear = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" });

/** The days left to a date, as whole days of the calendar: "today", "tomorrow", "in 6 days"; and
 *  in the narrow words a card's ages take ("in 6d"), where a card's third line has no room for
 *  the long ones beside two ages of 12 months. */
const daysLeft = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
const daysLeftShort = new Intl.RelativeTimeFormat(undefined, { numeric: "auto", style: "narrow" });

export function fullDate(at: Date): string {
  return dateWithYear.format(at);
}

export function shortDate(at: Date): string {
  return dateWithoutYear.format(at);
}

/** The calendar days from `now`'s date to `at`'s in the reader's time zone, as words: the long
 *  words by default, the narrow ones in the `short` form. */
export function daysLeftLabel(at: Date, now: number, form: RelativeTimeForm = "long"): string {
  const from = new Date(now);
  const days = Math.round(
    (Date.UTC(at.getFullYear(), at.getMonth(), at.getDate()) -
      Date.UTC(from.getFullYear(), from.getMonth(), from.getDate())) /
      DAY_MS
  );
  return (form === "short" ? daysLeftShort : daysLeft).format(days, "day");
}

/** What the New token dialog offers as a token's expiry: a number of days from the mint, or a
 *  date the reader picks. */
export type ExpiryChoice = "7" | "30" | "90" | "366" | "date";

export const EXPIRY_CHOICES: readonly { readonly id: ExpiryChoice; readonly label: string }[] = [
  { id: "7", label: "7 days" },
  { id: "30", label: "30 days" },
  { id: "90", label: "90 days" },
  { id: "366", label: "366 days" },
  { id: "date", label: "A date…" },
];

/** The choice the dialog starts on: the expiry a mint that names none gets. */
export const DEFAULT_EXPIRY: ExpiryChoice = "90";

/** `at` as a date input's value, `YYYY-MM-DD`, in the reader's time zone. */
function dateInputValue(at: Date): string {
  const month = String(at.getMonth() + 1).padStart(2, "0");
  const day = String(at.getDate()).padStart(2, "0");
  return `${at.getFullYear()}-${month}-${day}`;
}

/** The dates a token minted at `now` may be given: from tomorrow, since an expiry is in the
 *  future, to the day 366 days ahead, as a date input's `min` and `max`. */
export function expiryDateRange(now: number): { readonly max: string; readonly min: string } {
  return {
    max: dateInputValue(new Date(now + LONGEST_DAYS * DAY_MS)),
    min: dateInputValue(new Date(now + DAY_MS)),
  };
}

/** The expiry `choice` gives a token minted at `now`, or undefined for a date that is empty or
 *  out of `expiryDateRange`. A number of days is that many whole days after `now`; a date is that
 *  day at `now`'s time of day. Either is held to `latestExpiry`, so a change of the clocks
 *  between the day and `now`, or a reader's clock ahead of the database's, moves it no further
 *  than the server takes. */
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
