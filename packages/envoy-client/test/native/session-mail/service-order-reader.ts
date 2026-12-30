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

/** @internal Up to which number the present log still holds what `read` has passed, also over the log's new identities. */
function sharedTo({ log }: Moment, { log_id, log_seq }: Reader["read"]): bigint {
  if (log_id === log.id) return log_seq;
  const left = log.returns.findIndex(({ before }) => before === log_id);
  return left === -1
    ? 0n
    : log.returns
        .slice(left)
        .reduce((low, { through }) => (through < low ? through : low), log_seq);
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
    ({ log_seq, writtenAt }) => log_seq <= sharedTo(moment, read) && now - writtenAt < RETAIN_MS
  );
  const kept = (isNewBucket ? undefined : row) ?? passed.at(-1);
  return { read, ...(kept === undefined ? {} : { row: kept }) };
}

export function gapsIn({ records }: Moment): Map<string, SessionMailPageGap> {
  return new Map((records.sessions.get(SESSION)?.gaps ?? []).map((gap) => [gap.gap_id, gap]));
}

/** @internal The newer of the log's list and the records' copy. Under another identity of the records the copy counts beside no list of
 * the log. Where both are one writing, the log's entry counts once it has gone back into this log, at a number that the copy does not
 * know yet. */
function newer(
  { log, records }: Moment,
  logged: StoredList | undefined,
  copy: StoredList | undefined
): StoredList | undefined {
  if (logged === undefined || copy === undefined) return logged ?? copy;
  const isBack =
    logged.write_id === copy.write_id &&
    logged.writtenLog === log.id &&
    (copy.list.log_id !== log.id || logged.log_seq > copy.log_seq);
  return isBack || copy.writtenRecords !== records.id || logged.count > copy.count ? logged : copy;
}

/** @internal The log's list and the records' copy, without one that has ended by its age where `now` is given. */
function standing({ log, records }: Moment, now?: number) {
  return [log, records].map(({ lists }) => {
    const list = lists.get(SESSION);
    const isEnded = list !== undefined && now !== undefined && now - list.writtenAt >= RETAIN_MS;
    return isEnded ? undefined : list;
  });
}

export function counted(moment: Moment, now?: number): StoredList | undefined {
  const [logged, copy] = standing(moment, now);
  return newer(moment, logged, copy);
}

const isSameEntry = (a: StoredList | undefined, b: StoredList) =>
  a?.write_id === b.write_id && a.log_seq === b.log_seq;

/** @internal The list that a step has put into the log. */
export function wentIn(before: Moment, after: Moment): StoredList | undefined {
  const [old, list] = [before, after].map(({ log }) => log.lists.get(SESSION));
  return list === undefined || isSameEntry(old, list) ? undefined : list;
}

/** @internal What the stores show of the list in force. The log lacks it where only a log before this one had it (`isGone`), or where
 * fan-out has passed it and its row names another one (`isPassed`), unless that row stands above every list (`isAbove`). */
export function inForce(moment: Moment, reader: Reader, now: number) {
  const { log } = moment;
  const [logged, copy] = standing(moment, now);
  const current = newer(moment, logged, copy);
  const isHere = (list: StoredList | undefined): list is StoredList => list?.list.log_id === log.id;
  const row = isHere(reader.row) ? reader.row : undefined;
  const isAbove =
    row !== undefined &&
    ![logged, current].some((list) => isHere(list) && list.log_seq >= row.log_seq);
  const stands = current !== undefined && isSameEntry(logged, current);
  const isGone = current !== undefined && !stands && !isHere(current);
  const isPassed =
    current !== undefined &&
    !isGone &&
    !isAbove &&
    reader.read.log_id === log.id &&
    reader.read.log_seq >= current.log_seq &&
    !isSameEntry(row, current);
  return { logged, copy, current, row, isHere, isAbove, stands, isGone, isPassed };
}

/** @internal The list by which fan-out, which reads the log in its order, comes to the number `log_seq`. */
export function listAt(moment: Moment, reader: Reader, log_seq: bigint): StoredList | undefined {
  return (
    unreadLists(reader, moment)
      .filter((list) => list.log_seq < log_seq)
      .at(-1) ?? reader.row
  );
}

/** @internal The list of this `base` is lost. It counts as a number of the present log under its own identity, where the log's last new
 * identity has kept it, or where the log still has its list there. Then it is held against the list in force, if that one has the
 * present identity or the same one as the `base`. Else, and below the list in force, the log has to have it. A number that the log
 * has let go by its age proves nothing there. */
export function isBaseLost(
  moment: Moment,
  base: SessionListBase,
  now: number,
  current: StoredList | undefined
): boolean {
  const { log } = moment;
  const ended = log.writes.filter(({ at }) => now - at >= RETAIN_MS).at(-1)?.through ?? 0n;
  const isReadable = base.list_seq > ended;
  const stands =
    isReadable &&
    listsIn(moment).some(
      ({ list, log_seq }) => log_seq === base.list_seq && list.write === base.write
    );
  const last = log.returns.at(-1);
  const isOfLog =
    stands ||
    base.log_id === log.id ||
    (last?.before === base.log_id && base.list_seq <= last.through);
  const inForce =
    current !== undefined && [log.id, base.log_id].includes(current.list.log_id)
      ? current.list
      : undefined;
  if (isOfLog && inForce !== undefined && base.list_seq >= inForce.list_seq)
    return base.list_seq > inForce.list_seq || base.write !== inForce.write;
  return !stands && (isReadable || (isOfLog && inForce === undefined));
}
