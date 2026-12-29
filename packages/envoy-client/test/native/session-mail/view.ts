import type { SessionListChange } from "@legion/contracts/envoy-native";
import { RETAIN_MS, type Recovery, recoveryOf } from "./recovery-view";
import type { ServiceState, SessionRecord, StoredList } from "./types";

const WHOLE_WAIT_MS = 60_000;

interface ListNumber {
  readonly log_id: string;
  readonly list_seq?: bigint;
}

export interface InForce {
  readonly current?: StoredList;
  /** @internal The log does not hold this list at its number, so it has to go in again. */
  readonly isMissing: boolean;
}

export interface ServiceView extends Recovery {
  readonly current?: StoredList;
  readonly isMissing: boolean;
  /** @internal The highest list number that the stores name. */
  readonly known: bigint;
  /** @internal The highest list number that a call named. */
  readonly named: bigint;
  readonly wanted: SessionRecord["whole_wanted"];
  readonly isBaseLost: boolean;
  /** @internal A list that the log lacks waits for the whole one that is asked for, a minute at most. */
  readonly isRepairDue: boolean;
  readonly isListLost: boolean;
  readonly takenOff: ReadonlyMap<string, readonly string[]>;
  readonly canWrite: boolean;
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
  const [logged, saved] = [log, records].map(({ lists }) => {
    const entry = lists.get(session);
    return entry !== undefined && now - entry.writtenAt < RETAIN_MS ? entry : undefined;
  });
  const isLoggedNewer =
    logged !== undefined &&
    (saved === undefined ||
      logged.count > saved.count ||
      (logged.write_id === saved.write_id &&
        logged.writtenLog === log.id &&
        (saved.writtenLog !== log.id || logged.list.list_seq > saved.list.list_seq)));
  const current = isLoggedNewer ? logged : saved;
  if (current === undefined) return { isMissing: false };
  return logged?.write_id === current.write_id && logged.list.list_seq === current.list.list_seq
    ? { current: { ...current, list: logged.list }, isMissing: false }
    : { current, isMissing: true };
}

/** @internal What stands and what is still owed to a session, worked out from the stores without a change. */
export function serviceView(
  state: ServiceState,
  session: string,
  now: number,
  base?: ListNumber
): ServiceView {
  const { log, records, settings } = state;
  const { current, isMissing } = listInForce(state, session, now);
  const recovery = recoveryOf(state, session, now, current);
  const { record, losses, isNewLog, isNewRecords, isNewMailbox } = recovery;
  let wanted = record.whole_wanted;
  const known = highest(log.id, [
    log.lists.get(session)?.list,
    records.lists.get(session)?.list,
    wanted && { log_id: wanted.log_id, list_seq: wanted.above },
  ]);
  const named = highest(log.id, [record.list_floor, base]);
  if (wanted !== undefined && wanted.log_id !== log.id)
    wanted = { log_id: log.id, every: true, since: wanted.since };
  if (
    (isNewLog && isNewRecords) ||
    (current === undefined && (isNewLog || isNewRecords || isNewMailbox))
  )
    wanted = { ...wanted, log_id: log.id, every: true, since: wanted?.since ?? now };
  const inForce = highest(log.id, [current?.list]);
  const isLost = named > inForce && named > (wanted?.above ?? 0n);
  const isBaseLost = isLost && (wanted === undefined || wanted.above !== undefined);
  if (isLost) wanted = { ...wanted, log_id: log.id, above: named, since: now };
  const isWholeAwaited =
    wanted?.above !== undefined && wanted.above > inForce && now - wanted.since < WHOLE_WAIT_MS;
  const isRepairDue = isMissing && !isWholeAwaited;
  const isListLost = isRepairDue && !isNewLog;
  return {
    ...recovery,
    current,
    isMissing,
    known,
    named,
    wanted,
    isBaseLost,
    isRepairDue,
    isListLost,
    takenOff: current?.list.taken_off ?? new Map(),
    canWrite:
      log.last >= known &&
      log.last >= named &&
      (settings.canNoteGaps || (losses.length === 0 && !isLost && !isListLost)),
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
