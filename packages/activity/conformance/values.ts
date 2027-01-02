/*
 * What one member of an answer reads as, and when two readings of it agree. The API design's
 * "Parity" paragraph sets the rule the driver follows: each number, boolean, identifier and
 * timestamp exactly, each timestamp as an instant, and each reason by whether it is null.
 */

import type { Scalar } from "./pointer";

export type Kind = "number" | "duration" | "usd" | "identifier" | "timestamp" | "reason";

/** What a side gives for a member. */
export type Reading =
  | { value: Scalar }
  /** The side's read gives no such number, and the design says so. */
  | { none: string }
  /** The side has no such row, and it should have. */
  | { missing: string };

const rfc3339 =
  /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?([Zz]|[+-]\d{2}:\d{2})$/;

/**
 * The instant a timestamp names, as epoch milliseconds and nanoseconds, or null when the text is
 * no RFC 3339 time. Two servers may write one instant with different fractions or offsets, so a
 * timestamp is compared as the instant, never as the text. Zeros after a fraction's ninth digit
 * name no finer instant, so `.1234567890` is `.123456789`; a digit past the ninth that is not 0
 * names another instant. A day from 29 to 31 past its month's end, such as 30 February, and the
 * time 24:00:00 with no fraction above zero are no RFC 3339 time, though `Date.parse` rolls them
 * over into the next day, month or year; nor is any other field out of its range, such as day 32
 * or 24:30, which `Date.parse` refuses.
 */
export function canonicalInstant(text: string): string | null {
  const match = rfc3339.exec(text);
  if (match === null) return null;
  const [, year, month, day, hour, minute, second, fraction = "", offset = "Z"] = match;
  const [y, mo, d] = [Number(year), Number(month), Number(day)];
  const [offsetHour, offsetMinute] = /^[+-](\d{2}):(\d{2})$/.exec(offset)?.slice(1).map(Number) ?? [
    0, 0,
  ];
  const inRange =
    mo >= 1 &&
    mo <= 12 &&
    d >= 1 &&
    d <= new Date(Date.UTC(y, mo, 0)).getUTCDate() &&
    Number(hour) <= 23 &&
    Number(minute) <= 59 &&
    Number(second) <= 59 &&
    (offsetHour ?? 0) <= 23 &&
    (offsetMinute ?? 0) <= 59;
  if (!inRange) return null;
  const ms = Date.parse(
    `${year}-${month}-${day}T${hour}:${minute}:${second}${offset.toUpperCase()}`
  );
  const digits = fraction.padEnd(9, "0");
  const nanos = digits.slice(0, 9) + digits.slice(9).replace(/0+$/, "");
  return Number.isFinite(ms) ? `${ms}.${nanos}` : null;
}

/**
 * The key that joins rows by a time: the instant an RFC 3339 time names, or else the text itself,
 * marked as text. An instant's key is a number of milliseconds, a dot and the nanosecond digits, so
 * it never starts with the mark, and a text that is no time, even one written as an instant's key,
 * never joins that instant.
 */
export function timeKey(text: string): string {
  return canonicalInstant(text) ?? `text ${text}`;
}

export function sameValue(kind: Kind, page: Scalar, api: Scalar): boolean {
  if (kind === "reason") return (page === null) === (api === null);
  if (page === null || api === null) return page === api;
  if (kind === "timestamp") {
    const [left, right] = [canonicalInstant(String(page)), canonicalInstant(String(api))];
    return left === null || right === null ? String(page) === String(api) : left === right;
  }
  // The answer sends a duration as the exact decimal of its nanoseconds; the page's own read
  // rounds each one to a whole millisecond (server/surfaces/experiment/read.ts `rounded`). A
  // duration is equal when the page holds that rounding of the answer's number.
  if (kind === "duration")
    return (
      typeof page === "number" &&
      typeof api === "number" &&
      (page === api || (Number.isInteger(page) && Math.round(api) === page))
    );
  // Each side is rounded from its own number, in decimal: the answer sends 6 places, and dividing
  // an already rounded amount in binary can land a half below the decimal result (for example,
  // 0.123457 / 2 gives 0.061728 where the decimal rounding of the source gives 0.061729).
  if (kind === "usd")
    return (
      typeof page === "number" && typeof api === "number" && page.toFixed(6) === api.toFixed(6)
    );
  if (kind === "identifier") return String(page) === String(api);
  return page === api;
}

export function showValue(value: Scalar): string {
  return value === null
    ? "null"
    : typeof value === "string"
      ? JSON.stringify(value)
      : String(value);
}
