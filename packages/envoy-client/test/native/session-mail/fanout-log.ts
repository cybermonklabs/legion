import { endedThrough } from "./log";
import { RETAIN_MS } from "./recovery-view";
import type {
  FanoutRow,
  FanoutStore,
  LogEntry,
  LogStore,
  RecordStore,
  ServiceState,
  StoredList,
} from "./types";

const ENDED_MS = RETAIN_MS - 3_600_000;

export function taken(entry: StoredList, { id }: RecordStore, isGapDue = false): FanoutRow {
  return { ...structuredClone(entry), isGapDue, takenUnder: id };
}

/** @internal The row after fan-out has read `entry`. A list that rests on another one than the row names shows a loss, but for two
 * cases. The row's entry was taken under another identity of the log or the records: the service's own gap tells that loss. Or it
 * had ended by its age: it is below the log's first number, and was old enough when `entry` was stored. */
export function nextRow(
  row: FanoutRow | undefined,
  { entry, storedAt }: Extract<LogEntry, { readonly kind: "list" }>,
  { log, records }: Pick<ServiceState, "log" | "records">,
  now: number
): FanoutRow {
  const isBroken =
    row !== undefined &&
    row.list.log_id === entry.list.log_id &&
    row.takenUnder === records.id &&
    !(storedAt - row.writtenAt >= ENDED_MS && row.log_seq <= endedThrough(log, now)) &&
    row.write_id !== entry.write_id &&
    row.write_id !== entry.write_before;
  return taken(entry, records, isBroken || row?.isGapDue);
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

/** @internal The number up to which fan-out has copied for this session. */
export function passedFor(
  { place, behind }: FanoutStore,
  { id }: LogStore,
  session: string
): bigint {
  const at = behind.get(session) ?? place;
  return at.log_id === id ? at.log_seq : 0n;
}

/** @internal Fan-out wrote a row for the entry at `log_seq` under this bucket. A start that cannot be compared counts as passed. */
export function hadRow({ began }: FanoutStore, { id }: LogStore, log_seq: bigint): boolean {
  return began === undefined || began.log_id !== id || log_seq >= began.log_seq;
}

/** @internal Whether a session without a row had one that is lost: it is not new, and fan-out has passed an entry of it under this
 * bucket. `entry` names the one before it, if the log had any. */
export function isRowLost(
  fanout: FanoutStore,
  log: LogStore,
  { write_before, first_write }: StoredList,
  hasMail: boolean
): boolean {
  const before = log.entries.find(
    (read) => read.kind === "list" && read.entry.write_id === write_before
  );
  const isNew = write_before === undefined && first_write === undefined && !hasMail;
  const passed = before?.kind === "list" ? before.entry.log_seq : -1n;
  return !isNew && hadRow(fanout, log, passed);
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
