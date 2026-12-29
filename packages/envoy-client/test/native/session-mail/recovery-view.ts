import type { Loss } from "./gaps";
import type { Entry, ServiceState, SessionRecord, StoredList } from "./types";

export const RETAIN_MS = 72 * 60 * 60 * 1_000;

/** @internal What follows for a session's record from the stores as they are now. `record` is a copy. */
export interface Recovery {
  readonly record: SessionRecord;
  readonly isNewLog: boolean;
  readonly isNewRecords: boolean;
  readonly isNewMailbox: boolean;
  readonly isListLost: boolean;
  readonly losses: readonly Loss[];
  readonly untold: readonly Entry[];
}

export function expired(entry: Entry, now: number): boolean {
  return now - (entry.type === "copy" ? entry.message.first_at : entry.first_at) >= RETAIN_MS;
}

export function gone(entry: Entry, now: number): boolean {
  return (entry.type === "copy" && entry.lost) || expired(entry, now);
}

export function unknownLoss(now: number): Loss {
  return { since: now - RETAIN_MS, open_start: true };
}

export function freshRecord(
  state: ServiceState,
  session: string,
  now: number,
  current?: StoredList
): SessionRecord {
  const missing = current !== undefined || (state.mailboxes.entries.get(session)?.length ?? 0) > 0;
  return {
    mailbox_id: state.mailboxes.id,
    log_id: current?.writtenLog ?? state.log.id,
    records_id: missing ? "" : state.records.id,
    stated_records_id: missing ? "" : state.records.id,
    writtenAt: now,
    place: { seq: 0n, log_id: state.log.id, log_seq: 0n },
    refused: [],
    gaps: [],
    told: [],
  };
}

function recovered(
  recovery: { readonly before: string; readonly at: number } | undefined,
  before: string,
  now: number
): Loss {
  return recovery?.before === before ? { since: recovery.at } : unknownLoss(now);
}

function cut(record: SessionRecord, state: ServiceState, entries: readonly Entry[]): void {
  const { mailboxes, log } = state;
  if (record.mailbox_id === mailboxes.id) return;
  const through =
    mailboxes.recovery?.before === record.mailbox_id ? mailboxes.recovery.through : 0n;
  if (record.place.seq > through) {
    let last: Entry | undefined;
    for (const entry of entries) {
      if (entry.seq > through) break;
      last = entry;
    }
    record.place =
      last === undefined
        ? { seq: 0n, log_seq: 0n, log_id: log.id }
        : { seq: last.seq, log_seq: last.log_seq, log_id: last.log_id };
  }
  record.refused = record.refused.filter(({ seq }) => seq <= through);
  record.told = record.told.filter((seq) => seq <= through);
}

function entriesLost(
  entries: readonly Entry[],
  untold: readonly Entry[],
  now: number
): readonly Loss[] {
  const gaps = untold.flatMap((entry) => (entry.type === "gap" ? [{ since: entry.first_at }] : []));
  const copies = untold.filter((entry) => entry.type === "copy");
  const first = copies[0];
  const last = copies.at(-1);
  if (first === undefined || last === undefined) return gaps;
  const before = entries[entries.indexOf(first) - 1];
  const isKnown =
    before !== undefined && !gone(before, now) && !copies.some((entry) => expired(entry, now));
  const since = before?.type === "gap" ? before.first_at : before?.storedAt;
  const loss = isKnown && since !== undefined ? { since } : unknownLoss(now);
  return [...gaps, { ...loss, last_lost: last.seq }];
}

export function recoveryOf(
  state: ServiceState,
  session: string,
  now: number,
  current: StoredList | undefined,
  isMissing: boolean
): Recovery {
  const { log, records, mailboxes } = state;
  const stored = records.sessions.get(session);
  const isKept = stored !== undefined && now - stored.writtenAt < RETAIN_MS;
  const entries = mailboxes.entries.get(session) ?? [];
  const record = isKept ? structuredClone(stored) : freshRecord(state, session, now, current);
  const isNewLog = record.log_id !== log.id;
  const isNewRecords = record.records_id !== records.id;
  const isNewMailbox = record.mailbox_id !== mailboxes.id;
  const isListLost = isMissing && !isNewLog;
  cut(record, state, entries);
  const lost = entries.filter((entry) => entry.type === "gap" || gone(entry, now));
  record.told = record.told.filter((seq) => lost.some((entry) => entry.seq === seq));
  const untold = lost.filter(
    ({ seq }) =>
      seq > record.place.seq &&
      !record.told.includes(seq) &&
      !record.refused.some((copy) => copy.seq === seq)
  );
  const losses: readonly Loss[] = [
    ...(isNewMailbox ? [recovered(mailboxes.recovery, record.mailbox_id, now)] : []),
    ...(isNewLog ? [recovered(log.recovery, record.log_id, now)] : []),
    ...(isNewRecords || isListLost ? [unknownLoss(now)] : []),
    ...entriesLost(entries, untold, now),
  ];
  return { record, isNewLog, isNewRecords, isNewMailbox, isListLost, losses, untold };
}
