import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import type { LogStore, Moment, SessionRecord, StoredList } from "./types";

/** @internal How long a list, a message and the session's record live. */
export const RETAIN_MS = 72 * HOUR;

/** @internal A `base` that lies further above the log's last number than this can count as null. */
const MOST_AHEAD = 1_000_000n;

/** @internal The list by which fan-out copies, and the identity that the records had when it took that one. */
export interface ReadRow extends StoredList {
  readonly takenUnder: string;
}

/** @internal What fan-out has read, worked out from the order's events and not from the place that the service keeps. */
export interface Reader {
  readonly read: { readonly log_id: string; readonly log_seq: bigint };
  readonly row?: ReadRow;
}

export function taken(list: StoredList, { records }: Moment): ReadRow {
  return { ...list, takenUnder: records.id };
}

export function listsIn({ log }: Moment): StoredList[] {
  return log.entries.flatMap((read) => (read.kind === "list" ? [read.entry] : []));
}

export function isUnread({ log_seq }: StoredList, { read }: Reader, { log }: Moment): boolean {
  return read.log_id !== log.id || log_seq > read.log_seq;
}

export function unreadLists(reader: Reader, moment: Moment): StoredList[] {
  return listsIn(moment).filter((list) => isUnread(list, reader, moment));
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
  const newest = unreadLists(reader, moment).at(-1);
  const row = newest === undefined ? reader.row : taken(newest, moment);
  return {
    read: { log_id: id, log_seq: read.log_id === id && read.log_seq > last ? read.log_seq : last },
    ...(row === undefined ? {} : { row: { ...row, writtenAt: renewedAt(row, moment, reader) } }),
  };
}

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
  const kept = isNewBucket ? undefined : row;
  const last = passed.at(-1);
  if (kept !== undefined || last === undefined) return { read, row: kept };
  return { read, row: taken(last, moment) };
}

/** @internal The lost number on the session's record, under the log's present identity. Its gap has told every number up to `above` that
 * fan-out's row names, and the program's list that ends it tells what passed by from `since` on. */
export function lostNumber(
  moment: Moment,
  now: number
): { readonly above: bigint; readonly since: number } | undefined {
  const { above, log_id, since } = recordOf(moment, now)?.whole_wanted ?? {};
  return log_id === moment.log.id && above !== undefined && since !== undefined
    ? { above, since }
    : undefined;
}

export function gapsIn(moment: Moment, now: number): Map<string, SessionMailPageGap> {
  return new Map((recordOf(moment, now)?.gaps ?? []).map((gap) => [gap.gap_id, gap]));
}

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

const unended = <T extends { readonly writtenAt: number }>(value: T | undefined, now: number) =>
  value === undefined || now - value.writtenAt >= RETAIN_MS ? undefined : value;

function standing({ log, records }: Moment, now: number) {
  return [log, records].map(({ lists }) => unended(lists.get(SESSION), now));
}

/** @internal The list that counts at this time. */
export function counted(moment: Moment, now: number): StoredList | undefined {
  const [logged, copy] = standing(moment, now);
  return newer(moment, logged, copy);
}

/** @internal The name of the session's last entry. A whole list goes in only if it gives that back. */
export function lastWrite(moment: Moment, now: number): string | null {
  return counted(moment, now)?.list.write ?? null;
}

/** @internal The highest number whose entry the log has let go by its age. */
export function endedTo({ writes }: LogStore, now: number): bigint {
  return writes.filter(({ at }) => now - at >= RETAIN_MS).at(-1)?.through ?? 0n;
}

/** @internal The session's record, as long as it has not ended by its age. */
export function recordOf({ records }: Moment, now: number): SessionRecord | undefined {
  return unended(records.sessions.get(SESSION), now);
}

const isSameEntry = (a: StoredList | undefined, b: StoredList) =>
  a?.write_id === b.write_id && a.log_seq === b.log_seq;

/** @internal The list that a step has put into the log. */
export function wentIn(before: Moment, after: Moment): StoredList | undefined {
  const [old, list] = [before, after].map(({ log }) => log.lists.get(SESSION));
  return list === undefined || isSameEntry(old, list) ? undefined : list;
}

/** @internal What the stores show of the list in force. The log lacks it where only a log before this one had it (`isGone`), or where
 * fan-out has passed it and its row names another one (`isPassed`), unless that row stands above every list (`isAbove`). A newer list
 * that stands no higher than the one in the records has to go in again (`isBelowCopy`). A row that is not above the lost number on
 * the session's record has been told with that one (`isNoted`). */
export function inForce(moment: Moment, reader: Reader, now: number) {
  const { log } = moment;
  const [logged, copy] = standing(moment, now);
  const current = newer(moment, logged, copy);
  const isHere = (list: StoredList | undefined): list is StoredList => list?.list.log_id === log.id;
  const row = isHere(reader.row) ? reader.row : undefined;
  const isAbove =
    row !== undefined &&
    ![logged, current].some((list) => isHere(list) && list.log_seq >= row.log_seq);
  const isNoted =
    row !== undefined &&
    (isAbove || !isHere(current)) &&
    row.log_seq <= (lostNumber(moment, now)?.above ?? 0n);
  const stands = current !== undefined && isSameEntry(logged, current);
  const isGone = current !== undefined && !stands && !isHere(current);
  const isPassed =
    current !== undefined &&
    !isGone &&
    !isAbove &&
    reader.read.log_id === log.id &&
    reader.read.log_seq >= current.log_seq &&
    !isSameEntry(row, current);
  const isBelowCopy =
    current !== undefined &&
    current === logged &&
    isHere(copy) &&
    copy.writtenRecords === moment.records.id &&
    logged.log_seq <= copy.log_seq;
  const isLacking = isGone || isPassed || isBelowCopy;
  return { logged, copy, current, row, isHere, isAbove, isNoted, stands, isLacking };
}

/** @internal The list by which fan-out, which reads the log in its order, comes to the number `log_seq`. */
export function listAt(moment: Moment, reader: Reader, log_seq: bigint): StoredList | undefined {
  return (
    unreadLists(reader, moment)
      .filter((list) => list.log_seq < log_seq)
      .at(-1) ?? reader.row
  );
}

/** @internal No store has the list of this `base` any more. It counts as a number of the present log under its own identity, where the log's last new
 * identity has kept it, or where the log still has its list there. Then it is held against the list in force, if that one has the
 * present identity or the same one as the `base`. Else, and below the list in force, the log has to have it. A number that the log
 * has let go by its age proves nothing there. */
export function isBaseMissing(
  moment: Moment,
  base: SessionListBase | undefined,
  now: number
): base is SessionListBase {
  if (base === undefined) return false;
  const { log } = moment;
  const current = counted(moment, now);
  const isReadable = base.list_seq > endedTo(log, now);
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

/** @internal `isBaseMissing`, but for a number so high that it can count as null: no loss explains that one. */
export function isBaseLost(
  moment: Moment,
  base: SessionListBase | undefined,
  now: number
): base is SessionListBase {
  return isBaseMissing(moment, base, now) && base.list_seq <= moment.log.last + MOST_AHEAD;
}
