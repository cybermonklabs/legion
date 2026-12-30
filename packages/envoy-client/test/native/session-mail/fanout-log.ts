import { RETAIN_MS } from "./recovery-view";
import type { FanoutRow, FanoutStore, LogStore, StoredList } from "./types";

/** @internal The row after fan-out has read `entry`. A list that rests on another one than the row names shows a loss, unless the
 * row's number belongs to another log, or its list had ended by age when `entry` was stored. */
export function nextRow(
  row: FanoutRow | undefined,
  entry: StoredList,
  storedAt: number
): FanoutRow {
  const isBroken =
    row !== undefined &&
    storedAt - row.writtenAt < RETAIN_MS &&
    row.list.log_id === entry.list.log_id &&
    row.write_id !== entry.write_id &&
    row.write_id !== entry.write_before;
  return { ...structuredClone(entry), isGapDue: isBroken || row?.isGapDue === true };
}

/** @internal The number up to which fan-out has read the present log: the lowest of its place and the ends that the log has had since. */
export function readThrough({ place }: FanoutStore, { id, returns }: LogStore): bigint {
  const since =
    place.log_id === id
      ? returns.length
      : returns.findIndex(({ before }) => before === place.log_id);
  return returns
    .slice(since)
    .reduce((low, { through }) => (through < low ? through : low), place.log_seq);
}

/** @internal Fan-out wrote a row for the entry at `log_seq` under this bucket. A start that cannot be compared counts as passed. */
export function hadRow({ began }: FanoutStore, { id }: LogStore, log_seq: bigint): boolean {
  return began === undefined || began.log_id !== id || log_seq >= began.log_seq;
}

/** @internal The newest list of each session that fan-out has passed without a row to show for it. */
export function listsWithoutRow(
  { rows }: FanoutStore,
  { entries }: LogStore,
  through: bigint,
  now: number
): Map<string, StoredList> {
  const found = new Map<string, StoredList>();
  for (const read of entries)
    if (
      read.kind === "list" &&
      !rows.has(read.session) &&
      read.entry.log_seq <= through &&
      now - read.entry.writtenAt < RETAIN_MS
    )
      found.set(read.session, read.entry);
  return found;
}
