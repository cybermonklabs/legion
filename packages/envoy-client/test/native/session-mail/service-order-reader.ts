import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import type { Moment, StoredList } from "./types";

/** @internal How long a list, a message and the session's record live. */
export const RETAIN_MS = 72 * HOUR;

/** @internal What fan-out has read, worked out from the order's events and not from the place that the service keeps. */
export interface Reader {
  readonly read: { readonly log_id: string; readonly log_seq: bigint };
  readonly row?: StoredList;
}

export function listsIn({ log }: Moment): StoredList[] {
  return log.entries.flatMap((read) => (read.kind === "list" ? [read.entry] : []));
}

export function unreadLists({ read }: Reader, moment: Moment): StoredList[] {
  return listsIn(moment).filter(
    ({ log_seq }) => read.log_id !== moment.log.id || log_seq > read.log_seq
  );
}

/** @internal The time of the list's last writing that fan-out has seen or that the log holds. A log that comes back older, under
 * its own identity or a new one, takes nothing from it, and another write has no part in it. */
export function renewedAt(list: StoredList, moment: Moment, { row }: Reader): number {
  const same = [...listsIn(moment), ...(row === undefined ? [] : [row])].filter(
    ({ write_id }) => write_id === list.write_id
  );
  return Math.max(list.writtenAt, ...same.map(({ writtenAt }) => writtenAt));
}

export function readOn(reader: Reader, moment: Moment): Reader {
  const { id, last } = moment.log;
  const { read } = reader;
  const row = unreadLists(reader, moment).at(-1) ?? reader.row;
  return {
    read: { log_id: id, log_seq: read.log_id === id && read.log_seq > last ? read.log_seq : last },
    ...(row === undefined ? {} : { row: { ...row, writtenAt: renewedAt(row, moment, reader) } }),
  };
}

/** @internal Fan-out after a return of stores: a bucket under a new identity keeps no row, and a list that fan-out has passed
 * without a row is read from the log, where the log still has it and it has not ended by its age. */
export function readAnew(
  { read, row }: Reader,
  moment: Moment,
  isNewBucket: boolean,
  now: number
): Reader {
  const passed = listsIn(moment).filter(
    ({ log_seq, writtenAt }) =>
      read.log_id === moment.log.id && log_seq <= read.log_seq && now - writtenAt < RETAIN_MS
  );
  const kept = (isNewBucket ? undefined : row) ?? passed.at(-1);
  return { read, ...(kept === undefined ? {} : { row: kept }) };
}

export function gapsIn({ records }: Moment): Map<string, SessionMailPageGap> {
  return new Map((records.sessions.get(SESSION)?.gaps ?? []).map((gap) => [gap.gap_id, gap]));
}

/** @internal The newer of the log's list and the records' copy. Under another identity of the records the copy counts beside no list of
 * the log. */
export function newer(
  logged: StoredList | undefined,
  copy: StoredList | undefined,
  records_id: string
): StoredList | undefined {
  if (logged === undefined || copy === undefined) return logged ?? copy;
  return copy.writtenRecords !== records_id || logged.count > copy.count ? logged : copy;
}

/** @internal The list that counts, also one that has ended by its age where no `now` is given. */
export function counted({ log, records }: Moment, now?: number): StoredList | undefined {
  const [logged, copy] = [log, records].map(({ lists }) => {
    const list = lists.get(SESSION);
    const isEnded = list !== undefined && now !== undefined && now - list.writtenAt >= RETAIN_MS;
    return isEnded ? undefined : list;
  });
  return newer(logged, copy, records.id);
}

/** @internal The list of this `base` is lost: the list in force is another one or stands at another number, and the log has no list with
 * its `write` at that number. A number that the log has let go by its age proves nothing, and neither does one that the log's last
 * return has kept. */
export function isBaseLost(moment: Moment, base: SessionListBase, now: number): boolean {
  const { log } = moment;
  const current = counted(moment)?.list;
  if (base.log_id === log.id) {
    if (current?.log_id !== base.log_id || current.list_seq < base.list_seq) return true;
    if (current.list_seq === base.list_seq) return current.write !== base.write;
  } else {
    const last = log.returns.at(-1);
    if (last?.before === base.log_id && base.list_seq <= last.through) return false;
  }
  const ended = log.writes.filter(({ at }) => now - at >= RETAIN_MS).at(-1)?.through ?? 0n;
  return (
    base.list_seq > ended &&
    !listsIn(moment).some(
      ({ list, log_seq }) => log_seq === base.list_seq && list.write === base.write
    )
  );
}
