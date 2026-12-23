import { durationText } from "@legion/contracts/elapsed-text";

/** A measured duration, or "n/a" when there is nothing to measure. */
export function formatMinutes(v: number | null): string {
  return v === null ? "n/a" : durationText(v);
}
