import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { HOUR, SESSION } from "./bench";
import { text } from "./service-order-events";
import type { Moment, SessionRecord, StoredList } from "./types";

/** @internal How long a list, a message and the session's record live. */
export const RETAIN_MS = 72 * HOUR;

/** @internal A `base` that lies further above the log's last number than this can count as null. */
const MOST_AHEAD = 1_000_000n;

export interface ListNumber {
  readonly log_id: string;
  readonly list_seq: bigint;
}

/** @internal What fan-out has read, worked out from the order's events and not from the place that the service keeps. */
export interface Reader {
  readonly read: { readonly log_id: string; readonly log_seq: bigint };
  readonly row?: StoredList;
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
  const row = unreadLists(reader, moment).at(-1) ?? reader.row;
  return {
    read: { log_id: id, log_seq: read.log_id === id && read.log_seq > last ? read.log_seq : last },
    ...(row === undefined ? {} : { row: { ...row, writtenAt: renewedAt(row, moment, reader) } }),
  };
}

const gapName = ({ open_start: _, ...name }: SessionMailPageGap) => text(name);

export function gapsIn({ records }: Moment): Map<string, SessionMailPageGap> {
  return new Map(
    (records.sessions.get(SESSION)?.gaps ?? []).map((gap) => [gapName(gap), gap] as const)
  );
}

/** @internal The gap tells all from `at` on. It begins later only by the milliseconds whose names other gaps have. */
export function beginsBy(
  gap: SessionMailPageGap,
  at: number,
  others: ReadonlyMap<string, SessionMailPageGap>
): boolean {
  let first = at;
  while (first < gap.since && others.has(gapName({ ...gap, since: first }))) first += 1;
  return gap.since <= first;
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

/** @internal The session's record, as long as it has not ended by its age. */
export function recordOf({ records }: Moment, now: number): SessionRecord | undefined {
  return unended(records.sessions.get(SESSION), now);
}

/** @internal The highest lost number that a gap has told under the log's present identity. A number that fan-out's row or a `base`
 * names has a gap of its own only above it. */
export function toldNumber(moment: Moment, now: number): bigint {
  const wanted = recordOf(moment, now)?.whole_wanted;
  return wanted?.log_id === moment.log.id ? (wanted.above ?? 0n) : 0n;
}

/** @internal The `base` names a higher number than the list that counts, so both stores have lost its list. */
export function isBaseAbove(
  moment: Moment,
  base: ListNumber | undefined,
  now: number
): base is ListNumber {
  const list = counted(moment, now)?.list;
  return (
    base?.log_id === moment.log.id &&
    (list?.log_id !== base.log_id || base.list_seq > list.list_seq)
  );
}

/** @internal `isBaseAbove`, but for a number so high that it can count as null: no loss explains that one. */
export function isBaseLost(
  moment: Moment,
  base: ListNumber | undefined,
  now: number
): base is ListNumber {
  return isBaseAbove(moment, base, now) && base.list_seq <= moment.log.last + MOST_AHEAD;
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
