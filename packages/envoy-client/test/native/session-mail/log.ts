import type { ServiceState } from "./types";

/** @internal Takes the log to its next number, or to `through`. Fan-out reads each entry at once, and a log that was set back
 * and grows again does not take fan-out back. */
export function growLog(state: ServiceState, at: number, through = state.log.last + 1n): bigint {
  const { log, fanoutPlace } = state;
  log.last = through;
  log.lastAt = at;
  if (fanoutPlace.log_id !== log.id || fanoutPlace.log_seq < through)
    state.fanoutPlace = { log_id: log.id, log_seq: through };
  return through;
}
