import { z } from "zod";
import { SelectionError, type Window } from "./contract";

export const nanosPerMs = 1_000_000n;

function utcNanos(value: string): bigint | null {
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?Z$/.exec(value);
  if (match === null) return null;
  const [, second, fraction = ""] = match;
  const ms = Date.parse(`${second}Z`);
  if (!Number.isFinite(ms) || !new Date(ms).toISOString().startsWith(`${second}.`)) return null;
  return BigInt(ms) * nanosPerMs + BigInt(fraction.padEnd(9, "0"));
}

export function experimentBounds({ from, to }: Window) {
  const lower = utcNanos(from);
  const upper = utcNanos(to);
  return lower !== null && upper !== null && lower < upper ? { from: lower, to: upper } : null;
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
  const bounds = experimentBounds({ from, to });
  if (bounds === null)
    throw new SelectionError("Use a start time before the end time. Set both times in UTC.");
  return { from: formatExperimentTime(bounds.from), to: formatExperimentTime(bounds.to) };
}
