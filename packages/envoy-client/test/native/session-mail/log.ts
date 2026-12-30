import { RETAIN_MS } from "./recovery-view";
import type { LogStore, ServiceState } from "./types";

/** @internal Takes the log to its next number, or to `through`. */
export function growLog({ log }: ServiceState, at: number, through = log.last + 1n): bigint {
  log.last = through;
  log.lastAt = at;
  log.writes.push({ through, at });
  return through;
}

/** @internal The highest number whose entry has ended by its age. The log's first number is the next one. */
export function endedThrough({ writes }: LogStore, now: number): bigint {
  return writes.filter(({ at }) => now - at >= RETAIN_MS).at(-1)?.through ?? 0n;
}
