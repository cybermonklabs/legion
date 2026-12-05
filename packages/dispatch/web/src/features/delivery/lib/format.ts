import { durationText } from "@legion/contracts/elapsed-text";

/** What a measure with nothing to measure reads as: never a zero. */
export const NO_VALUE = "n/a";

/** A measured duration by the one rule (`durationText`: "4.6m", "45m", "3.5h", "2.1d"), with
 *  `extra` decimals past each bucket's usual ones where a toned figure takes them
 *  (`lib/target.ts`'s `judgeFigure`), each bucket keeping its unit; `NO_VALUE` when there is
 *  nothing to measure. The bucket limits are `durationText`'s, which format.test.ts holds. */
export function formatMinutes(v: number | null, extra = 0): string {
  if (v === null) return NO_VALUE;
  if (extra === 0) return durationText(v);
  if (v < 10) return `${v.toFixed(1 + extra)}m`;
  if (v < 60) return `${v.toFixed(extra)}m`;
  if (v < 1440) return `${(v / 60).toFixed(1 + extra)}h`;
  return `${(v / 1440).toFixed(1 + extra)}d`;
}

/** A success rate as a whole percentage; `NO_VALUE` when nothing ended in success or failure. */
export function formatRate(rate: number | null): string {
  return rate === null ? NO_VALUE : `${Math.round(rate * 100)}%`;
}

/** A share as a percentage to `digits` decimals: "4.96%". */
export function pct(v: number, digits = 1): string {
  return `${(v * 100).toFixed(digits)}%`;
}
