import type { Read } from "./time-split";

export type Ns = bigint;
export type ExactWindow = { fromNs: Ns; toNs: Ns };

/** Sentinel for an open end. Its negative is the sentinel for an open start. */
export const OPEN: Ns = 2n ** 62n;
const perMs = 1_000_000n;
const instant =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(Z|([+-])(\d{2}):(\d{2}))$/i;

function supported(ns: Ns): boolean {
  return -OPEN < ns && ns < OPEN;
}

export function nsOfMs(ms: number): Ns {
  if (Number.isSafeInteger(ms)) {
    const ns = BigInt(ms) * perMs;
    if (supported(ns)) return ns;
  }
  throw new TypeError(`millisecond instant ${ms} is outside the supported integer range`);
}

export function endNs(ms: number): Ns {
  return ms === Infinity || ms === Number.MAX_SAFE_INTEGER ? OPEN : nsOfMs(ms);
}

export function startNs(ms: number): Ns {
  return ms === -Infinity ? -OPEN : nsOfMs(ms);
}

export function emod(t: Ns, c: Ns): Ns {
  const remainder = t % c;
  return remainder < 0n ? remainder + c : remainder;
}

export function floorDiv(a: Ns, c: Ns): Ns {
  return (a - emod(a, c)) / c;
}

export function msText(ns: Ns): string {
  const magnitude = ns < 0n ? -ns : ns;
  const fraction = String(emod(magnitude, perMs)).padStart(6, "0").replace(/0+$/, "");
  return `${ns < 0n ? "-" : ""}${floorDiv(magnitude, perMs)}${fraction ? `.${fraction}` : ""}`;
}

/** A numeric millisecond projection for display. */
export function msOfNs(ns: Ns): number {
  return Number(ns) / 1e6;
}

function parse(text: string, label: "instant" | "window bound"): Read<Ns> {
  const match = instant.exec(text);
  const invalid = { missing: `${label} ${text} is not an RFC 3339 timestamp` };
  if (match === null || match[0] !== text) return invalid;
  const [, year, month, day, hour, minute, second, fraction = "", , sign, hours, minutes] = match;
  if (fraction.length > 9)
    return { missing: `${label} ${text} has more than nanosecond precision` };
  if (Number(hour) > 23 || Number(minute) > 59 || Number(second) > 59) return invalid;
  const offsetHours = Number(hours ?? 0);
  const offsetMinutes = Number(minutes ?? 0);
  if (offsetHours > 23 || offsetMinutes > 59) return invalid;

  const date = new Date(0);
  date.setUTCFullYear(Number(year), Number(month) - 1, Number(day));
  date.setUTCHours(Number(hour), Number(minute), Number(second), 0);
  if (
    date.getUTCFullYear() !== Number(year) ||
    date.getUTCMonth() !== Number(month) - 1 ||
    date.getUTCDate() !== Number(day)
  )
    return invalid;

  const offset = BigInt((offsetHours * 60 + offsetMinutes) * (sign === "-" ? -1 : 1));
  const ns =
    BigInt(date.getTime()) * perMs + BigInt(fraction.padEnd(9, "0")) - offset * 60_000_000_000n;
  return supported(ns) ? ns : { missing: `${label} ${text} is outside the supported range` };
}

export function parseInstant(text: string): Read<Ns> {
  return parse(text, "instant");
}

function windowBound(value: string | number): Read<Ns> {
  if (typeof value === "string") return parse(value, "window bound");
  if (Number.isSafeInteger(value) && supported(BigInt(value) * perMs)) return nsOfMs(value);
  return { missing: `window bound ${value} is outside the supported integer millisecond range` };
}

export function exactWindow(from: string | number, to: string | number): Read<ExactWindow> {
  const fromNs = windowBound(from);
  if (typeof fromNs !== "bigint") return fromNs;
  const toNs = windowBound(to);
  if (typeof toNs !== "bigint") return toNs;
  return toNs > fromNs ? { fromNs, toNs } : { missing: "window end must be after its start" };
}

export function floorMs(ns: Ns): number {
  return Number(floorDiv(ns, perMs));
}

export function ceilMs(ns: Ns): number {
  return -floorMs(-ns) + 0;
}
