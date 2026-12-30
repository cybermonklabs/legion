import type {
  SessionCallRefusal,
  SessionListBase,
  SessionListChange,
} from "@legion/contracts/envoy-native";
import { type BaseView, baseView } from "./base-view";
import { type Loss, noteRefusal } from "./gaps";
import { RETAIN_MS, type Recovery, recoveryOf, unknownLoss } from "./recovery-view";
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

export interface Look {
  readonly base?: SessionListBase | null;
  /** @internal The gaps that this call confirms, before it finds any other. */
  readonly ended?: readonly string[];
}

export interface ServiceView extends Recovery, BaseView {
  readonly current?: StoredList;
  readonly isOutOfPlace: boolean;
  /** @internal The log has not reached every number known for this session, so nothing goes in yet. */
  readonly isLogShort: boolean;
  readonly wanted: SessionRecord["whole_wanted"];
  /** @internal A list that the log lacks waits for the whole one that is asked for, a minute at most. */
  readonly isRepairDue: boolean;
  /** @internal The lists that this look finds lost: the one that a base names, and the one that the log lacks. */
  readonly listLosses: readonly Loss[];
  readonly toldList: SessionRecord["told_list"];
  readonly takenOff: ReadonlyMap<string, readonly string[]>;
  /** @internal Why the gap for what this look finds cannot be noted. */
  readonly refusal?: SessionCallRefusal;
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
export function listInForce(
  { log, records, cameBy }: ServiceState,
  session: string,
  now: number
): InForce {
  const [logged, copy] = [log, records].map(({ lists }) => {
    const entry = lists.get(session);
    if (
      entry === undefined ||
      now - entry.writtenAt >= RETAIN_MS ||
      entry.list.came_by !== cameBy.get(session)
    )
      return undefined;
    return entry.came_back === undefined || entry.writtenLog === log.id
      ? entry
      : { ...entry, came_back: { ...entry.came_back, after: 0n } };
  });
  const saved = logged === undefined || copy?.writtenRecords === records.id ? copy : undefined;
  const isSameEntry = logged !== undefined && logged.list.write === saved?.list.write;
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
  { base = null, ended = [] }: Look = {}
): ServiceView {
  const { log, records, mailboxes } = state;
  const { current, isOutOfPlace, isCopyOlder } = listInForce(state, session, now);
  const recovery = recoveryOf(state, session, now, current);
  const { record, losses, isNewLog, isNewRecords, isNewMailbox } = recovery;
  record.gaps = record.gaps.filter(({ gap_id }) => !ended.includes(gap_id));
  let wanted = record.whole_wanted;
  if (wanted !== undefined && wanted.log_id !== log.id)
    wanted = { log_id: log.id, every: true, since: wanted.since };
  if (
    (isNewLog && isNewRecords) ||
    (current === undefined && (isNewLog || isNewRecords || isNewMailbox))
  )
    wanted = { ...wanted, log_id: log.id, every: true, since: wanted?.since ?? now };
  let known = highest(log.id, [
    log.lists.get(session)?.list,
    records.lists.get(session)?.list,
    wanted && { log_id: wanted.log_id, list_seq: wanted.above },
  ]);
  for (const { type, log_id, log_seq } of mailboxes.entries.get(session) ?? [])
    if (type === "copy" && log_id === log.id && log_seq > known) known = log_seq;
  const inForce = highest(log.id, [current?.list]);
  const judged = baseView(log, now, base, {
    current,
    known: known > log.last ? known : log.last,
  });
  const named = judged.baseLoss === undefined ? 0n : (judged.base?.list_seq ?? 0n);
  if (named > inForce && named > (wanted?.above ?? 0n))
    wanted = { ...wanted, log_id: log.id, above: named, since: now };
  const isLogShort = log.last < known || log.last < named;
  const isWholeAwaited =
    wanted?.above !== undefined && wanted.above > inForce && now - wanted.since < WHOLE_WAIT_MS;
  const { told_list } = record;
  const isTold =
    told_list?.log_id === current?.list.log_id && told_list?.list_seq === current?.list.list_seq;
  const isListLost =
    !isNewLog && ((isOutOfPlace && !isWholeAwaited && !isTold) || (isCopyOlder && !isNewRecords));
  const listLosses = [
    ...(judged.baseLoss === undefined ? [] : [judged.baseLoss]),
    ...(isListLost ? [unknownLoss(now)] : []),
  ];
  const refusal =
    losses.length + listLosses.length > 0 ? noteRefusal(state, record.gaps) : undefined;
  return {
    ...recovery,
    ...judged,
    current,
    isOutOfPlace,
    isLogShort,
    wanted,
    isRepairDue: isOutOfPlace && !isWholeAwaited && !isLogShort,
    listLosses,
    toldList:
      isOutOfPlace && (isTold || !isWholeAwaited) ? current && numberOf(current) : undefined,
    takenOff: current?.list.taken_off ?? new Map(),
    ...(refusal === undefined ? {} : { refusal }),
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
