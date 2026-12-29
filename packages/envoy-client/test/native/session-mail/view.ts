import type { SessionListChange, SessionMailGap } from "@legion/contracts/envoy-native";
import { hasRoom, sameGap } from "./gaps";
import { RETAIN_MS, type Recovery, recoveryOf } from "./recovery-view";
import type { ServiceState, SessionRecord, StoredList } from "./types";

const WHOLE_WAIT_MS = 60_000;

interface ListNumber {
  readonly log_id: string;
  readonly list_seq?: bigint;
}

export interface InForce {
  readonly current?: StoredList;
  /** @internal The log lacks this list, or holds it no higher than an older one, so it has to go in again. */
  readonly isOutOfPlace: boolean;
  /** @internal The list was written back once, and the copy does not know of it. */
  readonly isCopyOlder: boolean;
}

/** @internal What the call that looks has brought: the list that it names, and the gaps that its receipt ends. */
export interface Look {
  readonly base?: ListNumber;
  readonly ended?: readonly SessionMailGap[];
}

export interface ServiceView extends Recovery {
  readonly current?: StoredList;
  readonly isOutOfPlace: boolean;
  /** @internal The highest number in the log that is known for this session: a list goes in only above it. One that fan-out's row
   * or a base names above the standing list is in `wanted`. */
  readonly floor: bigint;
  /** @internal The log has not reached `floor`, so nothing goes in yet. */
  readonly isLogShort: boolean;
  readonly wanted: SessionRecord["whole_wanted"];
  /** @internal The list in force has to go into the log anew: the log lacks it, or a later one is lost.
   * It waits for the whole one that is asked for, a minute at most. */
  readonly isRepairDue: boolean;
  /** @internal This look finds a list lost: one that fan-out's row or a base names, or the one that the log lacks. */
  readonly isListLost: boolean;
  /** @internal Fan-out copies by the list in force. */
  readonly isRead: boolean;
  readonly toldList: SessionRecord["told_list"];
  readonly takenOff: ReadonlyMap<string, readonly string[]>;
  /** @internal Another gap can go into the session's record. */
  readonly canNote: boolean;
  readonly canSettle: boolean;
}

function numberOf({ list: { log_id, list_seq } }: StoredList) {
  return { log_id, list_seq };
}

function highest(log_id: string, numbers: readonly (ListNumber | undefined)[]): bigint {
  let high = 0n;
  for (const number of numbers)
    if (number?.log_id === log_id && number.list_seq !== undefined && number.list_seq > high)
      high = number.list_seq;
  return high;
}

/** @internal The one answer to which stored list counts. */
export function listInForce({ log, records }: ServiceState, session: string, now: number): InForce {
  const [logged, copy] = [log, records].map(({ lists }) => {
    const entry = lists.get(session);
    return entry !== undefined && now - entry.writtenAt < RETAIN_MS ? entry : undefined;
  });
  const saved = logged === undefined || copy?.writtenRecords === records.id ? copy : undefined;
  const isSameEntry = logged !== undefined && logged.write_id === saved?.write_id;
  const isHigher =
    logged !== undefined &&
    (logged.list.log_id !== saved?.list.log_id || logged.list.list_seq > saved.list.list_seq);
  const isLoggedNewer =
    logged !== undefined &&
    (saved === undefined ||
      logged.count > saved.count ||
      (isSameEntry && isHigher && logged.writtenLog === log.id));
  const current = isLoggedNewer ? logged : saved;
  if (logged === undefined || current === undefined)
    return { current, isOutOfPlace: current !== undefined, isCopyOlder: false };
  const stands = isLoggedNewer
    ? isHigher
    : isSameEntry && logged.list.list_seq === current.list.list_seq;
  return {
    current: stands ? { ...current, list: logged.list } : current,
    isOutOfPlace: !stands,
    isCopyOlder: isLoggedNewer && isSameEntry && saved?.list.log_id === log.id,
  };
}

/** @internal What stands and what is still owed to a session, worked out from the stores without a change. */
export function serviceView(
  state: ServiceState,
  session: string,
  now: number,
  { base, ended = [] }: Look = {}
): ServiceView {
  const { log, records, fanout, settings } = state;
  const { current, isOutOfPlace, isCopyOlder } = listInForce(state, session, now);
  const recovery = recoveryOf(state, session, now, current);
  const { record, losses, isNewLog, isNewRecords, isNewMailbox } = recovery;
  record.gaps = record.gaps.filter((gap) => !ended.some((saved) => sameGap(gap, saved)));
  const row = fanout.rows.get(session);
  let wanted = record.whole_wanted;
  if (wanted !== undefined && wanted.log_id !== log.id)
    wanted = { log_id: log.id, every: true, since: wanted.since };
  if (
    (isNewLog && isNewRecords) ||
    (current === undefined && (isNewLog || isNewRecords || isNewMailbox))
  )
    wanted = { ...wanted, log_id: log.id, every: true, since: wanted?.since ?? now };
  const named = highest(log.id, [base, row?.list]);
  const standing = highest(log.id, [current?.list, log.lists.get(session)?.list]);
  const isNamedLost = named > standing && named > (wanted?.above ?? 0n);
  if (isNamedLost) wanted = { ...wanted, log_id: log.id, above: named, since: now };
  const floor = highest(log.id, [
    { log_id: fanout.place.log_id, list_seq: fanout.place.log_seq },
    records.lists.get(session)?.list,
    wanted && { log_id: wanted.log_id, list_seq: wanted.above },
  ]);
  const isLogShort = log.last < floor;
  const isLaterLost = wanted?.above !== undefined && wanted.above > standing;
  const isWholeAwaited = isLaterLost && now - (wanted?.since ?? now) < WHOLE_WAIT_MS;
  const { told_list } = record;
  const isTold =
    told_list?.log_id === current?.list.log_id && told_list?.list_seq === current?.list.list_seq;
  const isListLost =
    isNamedLost ||
    (!isNewLog && ((isOutOfPlace && !isWholeAwaited && !isTold) || (isCopyOlder && !isNewRecords)));
  const canNote = settings.canNoteGaps && hasRoom(record, state.mailboxes.id);
  return {
    ...recovery,
    current,
    isOutOfPlace,
    floor,
    isLogShort,
    wanted,
    isRepairDue: (isOutOfPlace || isLaterLost) && !isWholeAwaited && !isLogShort,
    isListLost,
    isRead:
      current !== undefined &&
      !current.ended &&
      row?.write_id === current.write_id &&
      row.list.log_id === current.list.log_id &&
      row.list.list_seq === current.list.list_seq,
    toldList:
      isOutOfPlace && (isTold || !isWholeAwaited) ? current && numberOf(current) : undefined,
    takenOff: current?.list.taken_off ?? new Map(),
    canNote,
    canSettle: canNote || (losses.length === 0 && !isListLost),
  };
}

/** @internal How a `list` stands to the view: whether it hears `no_list`, and which gap a whole one brings. */
export function listBasis(
  { record, current, wanted }: ServiceView,
  { base, whole, new_session }: SessionListChange
) {
  const isNone =
    current === undefined ||
    current.ended ||
    (base === null ? wanted?.every === true : base.list_seq > current.list.list_seq);
  const isNew =
    new_session &&
    current === undefined &&
    record.place.seq === 0n &&
    record.gaps.length === 0 &&
    wanted === undefined;
  return {
    isNone,
    isNew,
    isGapDue: isNone && whole && current?.ended !== true && !isNew && wanted === undefined,
  };
}
