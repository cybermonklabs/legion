import type { SessionListChange } from "@legion/contracts/envoy-native";
import { hasRoom } from "./gaps";
import { RETAIN_MS, type Recovery, recoveryOf } from "./recovery-view";
import type { ServiceState, SessionRecord, StoredList } from "./types";

const WHOLE_WAIT_MS = 60_000;

interface ListNumber {
  readonly log_id: string;
  readonly list_seq?: bigint;
}

export interface InForce {
  readonly current?: StoredList;
  /** @internal The log lacks this list, so it has to go in again. */
  readonly isOutOfPlace: boolean;
  /** @internal The list was written back once, and the copy does not know of it. */
  readonly isCopyOlder: boolean;
}

export interface ServiceView extends Recovery {
  readonly current?: StoredList;
  readonly isOutOfPlace: boolean;
  /** @internal The highest number in the log that is known for this session: a list goes in only above it. */
  readonly floor: bigint;
  /** @internal The log has not reached `floor`, so nothing goes in yet. */
  readonly isLogShort: boolean;
  readonly wanted: SessionRecord["whole_wanted"];
  /** @internal A list that the log lacks waits for the whole one that is asked for, a minute at most. */
  readonly isRepairDue: boolean;
  /** @internal This look finds a list lost: the one that a base names, or the one that the log lacks. */
  readonly isListLost: boolean;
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
  const isWrittenBack =
    isSameEntry &&
    logged.writtenLog === log.id &&
    (logged.list.log_id !== saved.list.log_id || logged.list.list_seq > saved.list.list_seq);
  const isLoggedNewer =
    logged !== undefined && (saved === undefined || logged.count > saved.count || isWrittenBack);
  const current = isLoggedNewer ? logged : saved;
  if (logged === undefined || current === undefined)
    return { current, isOutOfPlace: current !== undefined, isCopyOlder: false };
  const stands = isLoggedNewer || (isSameEntry && logged.list.list_seq === current.list.list_seq);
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
  base?: ListNumber
): ServiceView {
  const { log, records, settings } = state;
  const { current, isOutOfPlace, isCopyOlder } = listInForce(state, session, now);
  const recovery = recoveryOf(state, session, now, current);
  const { record, losses, isNewLog, isNewRecords, isNewMailbox } = recovery;
  let wanted = record.whole_wanted;
  if (wanted !== undefined && wanted.log_id !== log.id)
    wanted = { log_id: log.id, every: true, since: wanted.since };
  if (
    (isNewLog && isNewRecords) ||
    (current === undefined && (isNewLog || isNewRecords || isNewMailbox))
  )
    wanted = { ...wanted, log_id: log.id, every: true, since: wanted?.since ?? now };
  const named = highest(log.id, [base]);
  const inForce = highest(log.id, [current?.list]);
  const isBaseLost = named > inForce && named > (wanted?.above ?? 0n);
  if (isBaseLost) wanted = { ...wanted, log_id: log.id, above: named, since: now };
  let floor = highest(log.id, [
    log.lists.get(session)?.list,
    records.lists.get(session)?.list,
    wanted && { log_id: wanted.log_id, list_seq: wanted.above },
  ]);
  const { fanoutPlace } = state;
  if (fanoutPlace.log_id === log.id && fanoutPlace.log_seq > floor) floor = fanoutPlace.log_seq;
  const isLogShort = log.last < floor;
  const isWholeAwaited =
    wanted?.above !== undefined && wanted.above > inForce && now - wanted.since < WHOLE_WAIT_MS;
  const { told_list } = record;
  const isTold =
    told_list?.log_id === current?.list.log_id && told_list?.list_seq === current?.list.list_seq;
  const isListLost =
    isBaseLost ||
    (!isNewLog && ((isOutOfPlace && !isWholeAwaited && !isTold) || (isCopyOlder && !isNewRecords)));
  const canNote = settings.canNoteGaps && hasRoom(record, state.mailboxes.id);
  return {
    ...recovery,
    current,
    isOutOfPlace,
    floor,
    isLogShort,
    wanted,
    isRepairDue: isOutOfPlace && !isWholeAwaited && !isLogShort,
    isListLost,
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
