import { durationText } from "@legion/contracts/elapsed-text";

/** A measured duration, or "n/a" when there is nothing to measure. */
export function formatMinutes(v: number | null): string {
  return v === null ? "n/a" : durationText(v);
}

/** A success rate as a whole percentage; "n/a" when nothing ended in success or failure. */
export function formatRate(rate: number | null): string {
  return rate === null ? "n/a" : `${Math.round(rate * 100)}%`;
}

/** A share as a percentage to `digits` decimals: "4.96%". */
export function pct(v: number, digits = 1): string {
  return `${(v * 100).toFixed(digits)}%`;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/** A `YYYY-MM-DD` day as the Pipeline page names it, "Oct 1"; anything else is an error. */
export function formatDue(day: string): string {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  const month = match === null ? undefined : MONTHS[Number(match[2]) - 1];
  if (match === null || month === undefined) throw new Error(`day ${day} is not YYYY-MM-DD`);
  return `${month} ${Number(match[3])}`;
}
