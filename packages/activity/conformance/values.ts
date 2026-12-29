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
 * timestamp is compared as the instant, never as the text.
 */
export function canonicalInstant(text: string): string | null {
  const match = rfc3339.exec(text);
  if (match === null) return null;
  const [, year, month, day, hour, minute, second, fraction = "", offset = "Z"] = match;
  const ms = Date.parse(
    `${year}-${month}-${day}T${hour}:${minute}:${second}${offset.toUpperCase()}`
  );
  return Number.isFinite(ms) ? `${ms}.${fraction.padEnd(9, "0")}` : null;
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
  // an already rounded amount in binary can land a half below the decimal result (T2's case:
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
