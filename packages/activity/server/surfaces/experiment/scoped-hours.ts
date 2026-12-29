import { hourMs } from "./storage";

const maxPieceMs = 168 * hourMs;

/** Adjacent requests covering [from, to), aligned to UTC hours and at most 168 hours each. */
export function* scopedHourPieces(from: number, to: number) {
  if (from >= to) return;
  const last = Math.ceil(to / hourMs) * hourMs;
  for (let since = Math.floor(from / hourMs) * hourMs; since < last; since += maxPieceMs)
    yield { since, until: Math.min(since + maxPieceMs, last) };
}
