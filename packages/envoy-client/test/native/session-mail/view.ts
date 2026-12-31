import type { SessionGapId, SessionListChange } from "@legion/contracts/envoy-native";
import { hasRoom, type Loss } from "./gaps";
import { type Confirmed, RETAIN_MS, type Recovery, recoveryOf, unknownLoss } from "./recovery-view";
import type { ServiceState, SessionRecord, StoredList } from "./types";

const WHOLE_WAIT_MS = 60_000;
const RENEW_MS = 6 * 60 * 60 * 1_000;

export interface InForce {
  readonly current?: StoredList;
  /** @internal The log lacks this list, or holds it no higher than an older one. The service need not know that yet. */
  readonly isOutOfPlace: boolean;
  /** @internal The list was written back once, and the copy does not know of it. */
  readonly isCopyOlder: boolean;
  /** @internal The log has the newer list, but no higher than the copy's number. */
  readonly isBelowCopy: boolean;
}

/** @internal What the call that looks has brought: the number that it names above the list in force, and what its receipt confirms
 * and ends. */
export interface Look {
  readonly named?: bigint;
  readonly confirmed?: Confirmed;
  readonly ended?: readonly SessionGapId[];
  readonly baseLoss?: Loss;
}

export interface ServiceView extends Recovery {
  readonly current?: StoredList;
  readonly isOutOfPlace: boolean;
  /** @internal The highest number in the log that is known for this session: a list goes in only above it. One that fan-out's row
   * or a base names above the standing list is in `wanted`. */
  readonly floor: bigint;
  /** @internal No list goes in yet: the log has not reached `floor`, or fan-out has no place in it. */
  readonly isLogClosed: boolean;
  readonly wanted: SessionRecord["whole_wanted"];
  /** @internal Nobody decides by the list in force. It has to go into the log again, which the log's new identity shows, or
   * fan-out's row, which names another one although fan-out has passed this one, or a refused write. Or the log is still below the
   * number on record for a list that had to go back: until it is there the call waits, also where the list stands again. */
  readonly isLacking: boolean;
  /** @internal A later list is lost and the whole one has not come within a minute, so the older one is renewed. */
  readonly isRenewalDue: boolean;
  /** @internal This look finds a list lost: one that fan-out's row or a base names, or the one in force. */
  readonly isListLost: boolean;
  /** @internal Fan-out copies by the list in force. */
  readonly isRead: boolean;
  readonly writeBack: SessionRecord["write_back"];
  readonly takenOff: ReadonlyMap<string, readonly string[]>;
  /** @internal Another gap can go into the session's record. */
  readonly canNote: boolean;
  readonly canSettle: boolean;
}

/** @internal The entry's own number, where that is a number of the log `log_id`. */
function placeIn(log_id: string, entry: StoredList | undefined): bigint {
  return entry?.list.log_id === log_id ? entry.log_seq : 0n;
}

function highest(...numbers: readonly bigint[]): bigint {
  return numbers.reduce((high, number) => (number > high ? number : high), 0n);
}

export function isSameEntry(a: StoredList | undefined, b: StoredList | undefined): boolean {
  return (
    a?.write_id === b?.write_id && a?.list.log_id === b?.list.log_id && a?.log_seq === b?.log_seq
  );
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
  const isSameWriting = logged !== undefined && logged.write_id === saved?.write_id;
  const isHigher =
    logged !== undefined &&
    (logged.list.log_id !== saved?.list.log_id || logged.log_seq > saved.log_seq);
  const isLoggedNewer =
    logged !== undefined &&
    (saved === undefined ||
      logged.count > saved.count ||
      (isSameWriting && isHigher && logged.writtenLog === log.id));
  const current = isLoggedNewer ? logged : saved;
  const stands = isLoggedNewer ? isHigher : isSameWriting && logged.log_seq === saved?.log_seq;
  return {
    current:
      stands && logged !== undefined && current !== undefined
        ? { ...current, list: logged.list }
        : current,
    isOutOfPlace: current !== undefined && !stands,
    isCopyOlder: isLoggedNewer && isSameWriting && saved?.list.log_id === log.id,
    isBelowCopy: isLoggedNewer && !isHigher,
  };
}

/** @internal The answer that no list counts. It names the session's last entry, of whichever stay on the path. */
export function noList(state: ServiceState, session: string, now: number) {
  const { log, records, cameBy } = state;
  const standing = [log, records]
    .map(({ lists }) => lists.get(session))
    .find((entry) => entry !== undefined && now - entry.writtenAt < RETAIN_MS);
  const last = listInForce(state, session, now).current ?? standing;
  const came_by = cameBy.get(session);
  return {
    status: "no_list" as const,
    last_write: last?.list.write ?? null,
    ...(came_by === undefined ? {} : { came_by }),
  };
}

/** @internal The number that fan-out's row names above the newest list, so both stores have lost it. An older entry can still stand in
 * the log at the row's number: that one is no loss. */
function lostRow(
  log_id: string,
  { current, logged, row }: Readonly<Record<"current" | "logged" | "row", StoredList | undefined>>
): bigint {
  const place = placeIn(log_id, row);
  return place > highest(placeIn(log_id, current), placeIn(log_id, logged)) ? place : 0n;
}

/** @internal What stands and what is still owed to a session, worked out from the stores without a change. */
export function serviceView(
  state: ServiceState,
  session: string,
  now: number,
  { named = 0n, ended = [], confirmed, baseLoss }: Look = {}
): ServiceView {
  const { log, records, fanout, settings } = state;
  const { current, isOutOfPlace, isCopyOlder, isBelowCopy } = listInForce(state, session, now);
  const recovery = recoveryOf(state, session, now, current, confirmed);
  const { record, isNewLog, isNewRecords, isNewMailbox } = recovery;
  record.gaps = record.gaps.filter((gap) => !ended.some((saved) => gap.gap_id === saved.gap_id));
  const storedRow = fanout.rows.get(session);
  const row = storedRow?.list.came_by === state.cameBy.get(session) ? storedRow : undefined;
  let wanted = record.whole_wanted;
  if (wanted !== undefined && wanted.log_id !== log.id)
    wanted = { log_id: log.id, every: true, since: wanted.since };
  if (
    (isNewLog && isNewRecords) ||
    (current === undefined && (isNewLog || isNewRecords || isNewMailbox))
  )
    wanted = { ...wanted, log_id: log.id, every: true, since: wanted?.since ?? now };
  const storedLog = log.lists.get(session);
  const logged = storedLog?.list.came_by === state.cameBy.get(session) ? storedLog : undefined;
  const byRow = lostRow(log.id, { current, logged, row });
  const lostAbove = highest(byRow, named);
  const isNamedLost = lostAbove > (wanted?.above ?? 0n);
  if (isNamedLost) wanted = { ...wanted, log_id: log.id, above: lostAbove, since: now };
  const isPlaced = fanout.place.log_id === log.id;
  const passed = isPlaced ? fanout.place.log_seq : 0n;
  const above = wanted?.above ?? 0n;
  const pending = record.write_back;
  const isNoted = pending !== undefined && pending.write_id === current?.write_id;
  const awaited = pending?.log_id === log.id ? pending.above : 0n;
  const floor = highest(passed, placeIn(log.id, records.lists.get(session)), above, awaited);
  const isLogClosed = !isPlaced || log.last < floor;
  const isRenewalDue =
    !isLogClosed &&
    above > highest(placeIn(log.id, current), placeIn(log.id, logged)) &&
    now - (wanted?.since ?? now) >= WHOLE_WAIT_MS;
  const isPassedOver =
    byRow === 0n &&
    current?.list.log_id === log.id &&
    passed >= current.log_seq &&
    !isSameEntry(row, current);
  const isRefused = isRenewalDue || (!isLogClosed && now - (current?.writtenAt ?? now) >= RENEW_MS);
  const isMissing =
    current !== undefined &&
    (isPassedOver ||
      (isOutOfPlace && (isNoted || current.list.log_id !== log.id || isBelowCopy || isRefused)));
  const isAwaited = log.last < awaited;
  const isLostUndated =
    isNamedLost || (!isNewLog && !isNoted && (isMissing || (isCopyOlder && !isNewRecords)));
  const losses = [
    ...recovery.losses,
    ...(baseLoss === undefined ? [] : [baseLoss]),
    ...(isLostUndated ? [unknownLoss(now)] : []),
  ];
  let writeBack: ServiceView["writeBack"];
  if (isMissing) writeBack = { write_id: current.write_id, log_id: log.id, above: floor };
  else if (isAwaited && pending !== undefined) writeBack = { ...pending, above: floor };
  const canNote =
    settings.canNoteGaps &&
    hasRoom(record, { kind: "lost", session, mailbox_id: state.mailboxes.id });
  return {
    ...recovery,
    losses,
    current,
    isOutOfPlace,
    floor,
    isLogClosed,
    wanted,
    isLacking: isMissing || isAwaited,
    isRenewalDue,
    isListLost: isLostUndated || baseLoss !== undefined,
    isRead: current !== undefined && !current.ended && isSameEntry(row, current),
    writeBack,
    takenOff: current?.list.taken_off ?? new Map(),
    canNote,
    canSettle: canNote || losses.length === 0,
  };
}

/** @internal How a `list` stands to the view: whether it hears `no_list`, and which gap a whole one brings. The first list after a move
 * brings none where it `reachesMove`: it counts from there, and the log is still the one of that time. */
export function listBasis(
  { record, current, wanted }: ServiceView,
  { base, whole, new_session }: SessionListChange,
  reachesMove: boolean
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
    isGapDue: isNone && whole && current?.ended !== true && !isNew && !reachesMove,
  };
}
