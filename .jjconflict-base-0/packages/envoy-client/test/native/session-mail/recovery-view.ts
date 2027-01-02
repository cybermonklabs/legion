import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { Loss } from "./gaps";
import type { CopyEntry, Entry, ServiceState, SessionRecord, StoredList } from "./types";

export const RETAIN_MS = 72 * 60 * 60 * 1_000;

/** @internal What follows for a session's record from the stores as they are now. `record` is a copy. */
export interface Recovery {
  readonly record: SessionRecord;
  readonly isNewLog: boolean;
  readonly isNewRecords: boolean;
  readonly isNewMailbox: boolean;
  readonly losses: readonly Loss[];
  readonly untold: readonly Entry[];
}

/** @internal What a receipt confirms, which moves a place before anything new is noted: the session's own receipt, or one of the
 * session that reads its mailbox now. */
export type Confirmed =
  | { readonly place?: SessionPlace; readonly context: string }
  | { readonly others_place: SessionPlace };

/** @internal Where the mailbox is read on. Over a handover that is the higher of two places, since others have read it too. */
export function readFrom(
  { place, others_place }: Pick<SessionRecord, "place" | "others_place">,
  current: StoredList | undefined
): SessionPlace {
  return current?.handover !== undefined && (others_place?.seq ?? 0n) > place.seq
    ? (others_place ?? place)
    : place;
}

function confirm(
  record: SessionRecord,
  confirmed: Confirmed,
  newest: Entry | undefined,
  current: StoredList | undefined
): void {
  if ("others_place" in confirmed) {
    const { seq, log_id, log_seq } = confirmed.others_place;
    const from = readFrom(record, current);
    record.others_place = seq > from.seq ? { seq, log_id, log_seq } : from;
    return;
  }
  const { place, context } = confirmed;
  if (place === undefined || (current?.context ?? record.context) !== context) return;
  const { seq, log_id, log_seq } =
    place.seq > (newest ?? record.place).seq ? (newest ?? record.place) : place;
  if (seq <= record.place.seq) return;
  record.place = { seq, log_id, log_seq };
  const { former_handled } = record;
  if (former_handled?.log_id === log_id && former_handled.log_seq <= log_seq)
    delete record.former_handled;
  record.refused = record.refused.filter((copy) => copy.seq > seq);
}

export function newestSeen(entries: readonly Entry[], ceiling?: bigint): Entry | undefined {
  return entries.filter(({ seq }) => ceiling === undefined || seq <= ceiling).at(-1);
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
    fanout_id: state.fanout.id,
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
  const last = newestSeen(entries, through);
  const end =
    last === undefined
      ? { seq: 0n, log_seq: 0n, log_id: log.id }
      : { seq: last.seq, log_seq: last.log_seq, log_id: last.log_id };
  if (record.place.seq > through) record.place = end;
  if (record.others_place !== undefined && record.others_place.seq > through)
    record.others_place = end;
  record.refused = record.refused.filter(({ seq }) => seq <= through);
  record.told = record.told.filter((seq) => seq <= through);
  const { given_again: open, late } = record;
  if (open !== undefined && open.next > through) delete record.given_again;
  else if (open !== undefined && open.to > through) record.given_again = { ...open, to: through };
  if (late !== undefined) record.late = late.filter(({ seq }) => seq <= through);
}

function newestNamed(entries: readonly Entry[], seq: bigint, now: number): Entry | undefined {
  const standing = entries.filter((entry) => !gone(entry, now));
  const named = new Set(
    standing.map((entry) => (entry.type === "copy" ? entry.copy.before : entry.before))
  );
  return standing.filter((entry) => entry.seq < seq && named.has(entry.seq)).at(-1);
}

function isRemoval(entry: Entry): entry is CopyEntry {
  return entry.type === "copy" && entry.message.kind === "project_removed";
}

function entriesLost(
  entries: readonly Entry[],
  untold: readonly Entry[],
  now: number
): readonly Loss[] {
  const gaps = untold.flatMap((entry) =>
    entry.type === "gap"
      ? [
          {
            since: entry.since,
            ...(entry.reason === "subagent_mail_before_list" ? {} : { open_start: true as const }),
          },
        ]
      : isRemoval(entry) && !gone(entry, now)
        ? [{ since: entry.message.first_at }]
        : []
  );
  const copies = untold.filter((entry) => entry.type === "copy" && gone(entry, now));
  const first = copies[0];
  const last = copies.at(-1);
  if (first === undefined || last === undefined) return gaps;
  const before = copies.some((entry) => expired(entry, now))
    ? undefined
    : newestNamed(entries, first.seq, now);
  const since = before?.type === "gap" ? before.first_at : before?.storedAt;
  const loss = since === undefined ? unknownLoss(now) : { since };
  return [...gaps, { ...loss, last_lost: last.seq }];
}

export function recoveryOf(
  state: ServiceState,
  session: string,
  now: number,
  current: StoredList | undefined,
  confirmed?: Confirmed
): Recovery {
  const { log, records, mailboxes } = state;
  const stored = records.sessions.get(session);
  const isKept = stored !== undefined && now - stored.writtenAt < RETAIN_MS;
  const entries = mailboxes.entries.get(session) ?? [];
  const record = isKept ? structuredClone(stored) : freshRecord(state, session, now, current);
  const isNewLog = record.log_id !== log.id;
  const isNewRecords = record.records_id !== records.id;
  const isNewMailbox = record.mailbox_id !== mailboxes.id;
  cut(record, state, entries);
  if (confirmed !== undefined)
    confirm(record, confirmed, newestSeen(entries, state.settings.seesUpTo), current);
  if (isNewRecords || isNewMailbox) record.maybe_up_to = entries.at(-1)?.seq ?? 0n;
  const isReplaced = current?.handover !== undefined;
  const lost = entries.filter(
    (entry) => entry.type === "gap" || gone(entry, now) || (isReplaced && isRemoval(entry))
  );
  record.told = record.told.filter((seq) => lost.some((entry) => entry.seq === seq));
  const untold = lost.filter(
    ({ seq }) =>
      seq > readFrom(record, current).seq &&
      !record.told.includes(seq) &&
      !record.refused.some((copy) => copy.seq === seq)
  );
  const losses: readonly Loss[] = [
    ...(isNewMailbox ? [recovered(mailboxes.recovery, record.mailbox_id, now)] : []),
    ...(isNewLog ? [recovered(log.returns.at(-1), record.log_id, now)] : []),
    ...(isNewRecords || record.fanout_id !== state.fanout.id ? [unknownLoss(now)] : []),
    ...entriesLost(entries, untold, now),
  ];
  return { record, isNewLog, isNewRecords, isNewMailbox, losses, untold };
}
