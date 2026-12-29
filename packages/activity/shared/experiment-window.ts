import { z } from "zod";
import { SelectionError, type Window } from "./contract";

export const nanosPerMs = 1_000_000n;

const timestampSyntax = "Use an RFC 3339 timestamp with seconds and an offset.";

/**
 * The instant `value` names, in epoch nanoseconds, or the reason it names none. The page's routes
 * and `/api/v2` both read a time here, so each of them refuses a time with the same words as
 * Dispatch's own `/api/v2`, which a conformance driver compares them against.
 */
export function utcNanos(value: string): bigint | string {
  // RFC 3339's year is four digits, so an extended year (`+010000-01-01T00:00:00Z`) is not one of
  // its timestamps and is refused here rather than in each caller.
  const match =
    /^(\d{4}-\d{2}-\d{2})T((?:[01]\d|2[0-3]):[0-5]\d:(?:[0-5]\d|60))(?:\.(\d+))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/i.exec(
      value
    );
  if (match === null) return timestampSyntax;
  const [, date = "", time = "", fraction = "", offset = "Z"] = match;
  const midnight = Date.parse(`${date}T00:00:00Z`);
  if (!Number.isFinite(midnight) || !new Date(midnight).toISOString().startsWith(`${date}T`))
    return `The date ${date} has an invalid day ${Number(date.slice(-2))}.`;
  if (time.endsWith(":60")) return "leap seconds are not supported";
  if (/[1-9]/.test(fraction.slice(9))) return "fractional seconds must be exact to a nanosecond";
  const ms = Date.parse(`${date}T${time}${offset.toUpperCase()}`);
  if (!Number.isFinite(ms)) return "The timestamp is outside the supported date range.";
  return BigInt(ms) * nanosPerMs + BigInt(fraction.slice(0, 9).padEnd(9, "0"));
}

function readBounds(from: string, to: string) {
  const lower = utcNanos(from);
  if (typeof lower === "string") return { message: lower, field: "from" };
  const upper = utcNanos(to);
  if (typeof upper === "string") return { message: upper, field: "to" };
  return lower < upper
    ? { from: lower, to: upper }
    : { message: "Use a start time before the end time." };
}

export function experimentBounds({ from, to }: Window) {
  const bounds = readBounds(from, to);
  return bounds.message === undefined ? bounds : null;
}

export function floorMillis(ns: bigint): bigint {
  return ns / nanosPerMs - (ns % nanosPerMs < 0n ? 1n : 0n);
}

export function formatExperimentTime(ns: bigint): string {
  const ms = floorMillis(ns);
  const iso = new Date(Number(ms)).toISOString();
  const tail = ns - ms * nanosPerMs;
  return tail === 0n
    ? iso
    : `${iso.slice(0, -1)}${String(tail).padStart(6, "0").replace(/0+$/, "")}Z`;
}

export const experimentWindowSchema = z
  .strictObject({ from: z.iso.datetime(), to: z.iso.datetime() })
  .refine((window) => experimentBounds(window) !== null);

export function parseExperimentWindow(from: string, to: string): Window {
  const bounds = readBounds(from, to);
  if (bounds.message !== undefined) throw new SelectionError(bounds.message, bounds.field);
  return { from: formatExperimentTime(bounds.from), to: formatExperimentTime(bounds.to) };
}
