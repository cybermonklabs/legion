import type { ServiceState } from "./types";

/** @internal Takes the log to its next number, or to `through`. */
export function growLog({ log }: ServiceState, at: number, through = log.last + 1n): bigint {
  log.last = through;
  log.lastAt = at;
  log.writes.push({ through, at });
  return through;
}
