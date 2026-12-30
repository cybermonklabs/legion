import { DAY_MS, latest } from "./clock";
import type { StoreName } from "./data";

export interface Message {
  readonly name: string;
  readonly kind: string;
  readonly messageId: string;
  readonly project: string;
  readonly topic: string | undefined;
  readonly hostTakes: number;
  readonly storedAt: number;
  readonly logId: string;
  readonly logSeq: number;
}

/** A copy without a message is fan-out's own entry that mail may be missing. */
export interface Copy {
  readonly seq: number;
  readonly before: number;
  readonly logId: string;
  readonly logSeq: number;
  readonly listSeq: number;
  readonly message: Message | undefined;
  readonly storedAt: number;
}

export interface Place {
  readonly seq: number;
  readonly logId: string;
  readonly logSeq: number;
}

export interface Handled {
  readonly logId: string;
  readonly logSeq: number;
  readonly messageId: string;
}

export interface Mailbox {
  id: string;
  last: number;
  copies: Copy[];
}

export interface Log {
  id: string;
  last: number;
  messages: Message[];
}

export interface StoredList {
  readonly logId: string;
  readonly seq: number;
  readonly listId: string;
  readonly topics: readonly string[];
  readonly context: string;
  readonly takenOff: ReadonlyMap<string, string>;
  readonly isEnded: boolean;
  readonly writtenAt: number;
}

/** `written` names every list since the start of the run, for what a caller's rights had lacked in between. */
export interface Lists {
  entry: StoredList | undefined;
  written: { readonly logId: string; readonly seq: number; readonly context: string }[];
}

export interface Gap {
  readonly kind: string;
  readonly mailboxId: string;
  readonly lastLost?: number;
  readonly since: number;
  readonly isOpenStart: boolean;
}

export interface Records {
  mailboxId: string;
  logId: string;
  place: Place;
  handled: Handled | undefined;
  gaps: Gap[];
  readonly noted: Set<string>;
  readonly refused: Set<string>;
  isRestored: boolean;
  wantsSignIn: boolean;
}

export interface Stores {
  mailboxes: Mailbox;
  log: Log;
  records: Records;
  lists: Lists;
}

export interface Moment {
  readonly at: number;
  readonly stores: Stores;
}

export function newStores(firstNumber: number, firstLog: number): Stores {
  const place = { seq: firstNumber, logId: "log-1", logSeq: firstLog };
  return {
    mailboxes: { id: "mailbox-1", last: firstNumber, copies: [] },
    log: { id: "log-1", last: firstLog, messages: [] },
    records: {
      mailboxId: "mailbox-1",
      logId: "log-1",
      place,
      handled: undefined,
      gaps: [],
      noted: new Set(),
      refused: new Set(),
      isRestored: false,
      wantsSignIn: false,
    },
    lists: { entry: undefined, written: [] },
  };
}

export function remember(stores: Stores, at: number): Moment {
  return { at, stores: structuredClone(stores) };
}

/** A log that comes back under another identity gets the service's own copy of the list, under a new number. */
export function restore(
  stores: Stores,
  store: StoreName,
  moment: Moment | undefined,
  newId: string | undefined,
  now: number
): void {
  const old = moment && structuredClone(moment.stores);
  switch (store) {
    case "mailboxes": {
      const { id } = stores.mailboxes;
      stores.mailboxes = { ...(old?.mailboxes ?? { last: 0, copies: [] }), id: newId ?? id };
      return;
    }
    case "log": {
      const { id } = stores.log;
      stores.log = { ...(old?.log ?? { last: 0, messages: [] }), id: newId ?? id };
      const { entry } = stores.lists;
      if (entry !== undefined && newId !== undefined) {
        writeList(stores, { ...entry, logId: newId, writtenAt: now });
      }
      return;
    }
    case "records":
      if (old !== undefined) stores.records = old.records;
      stores.records.isRestored = true;
      return;
    case "lists":
      stores.lists.entry = old?.lists.entry;
      return;
  }
}

export function nextInLog(stores: Stores): number {
  stores.log.last += 1;
  return stores.log.last;
}

/** Writes a list under the next number of the log. */
export function writeList(stores: Stores, list: Omit<StoredList, "seq">): StoredList {
  const entry = { ...list, seq: nextInLog(stores) };
  stores.lists.entry = entry;
  stores.lists.written.push({ logId: entry.logId, seq: entry.seq, context: entry.context });
  return entry;
}

export function listInForce(stores: Stores): StoredList | undefined {
  const { entry } = stores.lists;
  return entry?.isEnded ? undefined : entry;
}

export function sameGap(a: Gap, b: Gap): boolean {
  return (
    a.kind === b.kind &&
    a.mailboxId === b.mailboxId &&
    a.lastLost === b.lastLost &&
    a.since === b.since
  );
}

export function noteGap(records: Records, gap: Gap): void {
  let named = gap;
  while (records.gaps.some((other) => sameGap(other, named))) {
    named = { ...named, since: named.since + 1 };
  }
  records.gaps.push(named);
}

/** What each call of the service sees first: a store that is another one than its record names is a loss. */
export function noteLosses(stores: Stores, now: number): void {
  const { mailboxes, log, records } = stores;
  const lost = (isOpenStart: boolean): void =>
    noteGap(records, {
      kind: "lost",
      mailboxId: mailboxes.id,
      since: isOpenStart ? now - 3 * DAY_MS : now,
      isOpenStart,
    });
  if (records.isRestored) {
    records.isRestored = false;
    records.wantsSignIn = true;
    lost(true);
  }
  if (records.mailboxId !== mailboxes.id) {
    records.mailboxId = mailboxes.id;
    records.place = placeAt(stores, Math.min(records.place.seq, mailboxes.last));
    records.refused.clear();
    lost(false);
  }
  if (records.logId !== log.id) {
    records.logId = log.id;
    lost(false);
  }
}

/** The place of the last copy up to `seq`. The entries of fan-out have no number in the log. */
export function placeAt(stores: Stores, seq: number): Place {
  const { copies } = stores.mailboxes;
  const { place } = stores.records;
  const copy = latest(copies, (one) => one.seq <= seq && one.message !== undefined);
  if (copy === undefined) return seq === 0 ? { ...place, seq, logSeq: 0 } : { ...place, seq };
  return { seq, logId: copy.logId, logSeq: copy.logSeq };
}
