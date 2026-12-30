import type {
  HeartbeatMail,
  SessionMailCopy,
  SessionMailPage,
} from "@legion/contracts/envoy-native";
import { gapKey } from "../host";
import { SESSION } from "../messages";
import type { Gets, Item, Known, Mail, Place, SentWith } from "./known";
import { LONGER } from "./lanes";

const REST_MS = 5_000;
export const MOST_OPEN = 16;

function beginReading(mail: Mail): void {
  mail.reading += 1;
  mail.numberEver = Math.max(mail.numberEver, mail.numberMost);
  mail.lateNumber = 0;
  mail.hasPage = false;
  mail.isReset = false;
  mail.number = undefined;
  mail.numberMost = 0;
  mail.more = false;
  mail.isCut = false;
  mail.queue = [];
  mail.optional.clear();
  mail.hasLatePage = false;
}

export function mailLosesConnection({ mail }: Known): void {
  beginReading(mail);
  mail.hasPageOnConnection = false;
  mail.throughs = [];
  mail.gapHolds = [];
  mail.rows = mail.rows.filter(({ key }) => mail.open.has(key));
  mail.gapsHeardAt = undefined;
  mail.owesAgain = false;
  mail.repairMost = 0;
}

export function hearMailbox({ mail }: Known, id: string): void {
  if (mail.mailbox === id || mail.pastMailboxes.has(id)) return;
  const isFirst = mail.mailbox === undefined;
  if (mail.mailbox !== undefined) mail.pastMailboxes.add(mail.mailbox);
  mail.mailbox = id;
  if (isFirst) return;
  beginReading(mail);
  mail.numberEver = 0;
  mail.rows = [];
  mail.throughs = [];
  mail.gapHolds = [];
  mail.reach = 0;
  mail.reachMost = 0;
  mail.answered = undefined;
  mail.sentHighest = 0;
  mail.repairs = 0;
  mail.repairMost = 0;
  mail.highestGiven = 0;
}

export function placeOf(place: {
  readonly seq: bigint;
  readonly log_id: string;
  readonly log_seq: bigint;
}): Place {
  return { seq: Number(place.seq), logId: place.log_id, logSeq: Number(place.log_seq) };
}

export function addRow(mail: Mail, copy: SessionMailCopy): void {
  const seq = Number(copy.seq);
  if (mail.rows.some((row) => row.seq === seq)) return;
  mail.rows.push({
    key: copy.message_id,
    seq,
    logId: copy.log_id,
    logSeq: Number(copy.log_seq),
  });
}

/** Whether nothing more of this copy goes to the host in this program, or it is there now. */
export function isStarted(mail: Mail, key: string): boolean {
  const word = mail.words.get(key);
  const isOver = word !== undefined && word !== "not-now";
  return mail.open.has(key) || isOver || mail.refused.has(key) || mail.gapsSaved.has(key);
}

export function hearKnown(
  known: Known,
  heard: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number,
  isLate: boolean
): void {
  const { mail } = known;
  if (isLate && heard.mailbox_id !== mail.mailbox) return;
  hearMailbox(known, heard.mailbox_id);
  if (heard.mailbox_id !== mail.mailbox) return;
  const newest = Number(heard.newest.get(SESSION) ?? 0n);
  mail.reachMost = Math.max(mail.reachMost, newest);
  if (isLate) return;
  mail.reach = Math.max(mail.reach, newest);
  if (heard.gaps && sentAt >= mail.lastReceiptAt && !holdsGap(mail)) mail.gapsHeardAt = sentAt;
}

function holdsGap(mail: Mail): boolean {
  return mail.gapsOwed.size > 0 || mail.gapHolds.some(({ key }) => !mail.gapsSaved.has(key));
}

/** Whether a page can be used at all. One that cannot counts as no answer. */
export function isUsable(page: SessionMailPage, sent: SentWith | undefined): boolean {
  const own = page.through.get(SESSION);
  if (own === undefined) return false;
  return !(page.more && sent?.number !== undefined && Number(own.seq) <= sent.number);
}

export function hearPage(
  known: Known,
  page: SessionMailPage,
  sent: SentWith,
  isLate: boolean,
  isDropped: boolean,
  gets: Gets
): void {
  const { mail } = known;
  const isMine = sent.reading === mail.reading;
  const items = itemsOf(page, sent.number, gets);
  if (isLate || !isMine || isDropped) {
    if (page.mailbox_id !== mail.mailbox && !isLate) hearMailbox(known, page.mailbox_id);
    for (const item of items) mail.optional.set(item.key, item);
    mail.hasLatePage ||= isLate && isMine;
    if (!isLate || !isMine) return;
    mail.hasPageOnConnection = true;
    mail.lateNumber = Math.max(mail.lateNumber, Number(page.through.get(SESSION)?.seq ?? 0n));
    return;
  }
  hearMailbox(known, page.mailbox_id);
  const own = page.through.get(SESSION);
  if (own === undefined) return;
  const through = placeOf(own);
  if (!mail.hasPage || mail.isReset) {
    mail.rows = mail.rows.filter(({ key }) => mail.open.has(key));
    mail.throughs = [];
    mail.gapHolds = [];
  }
  mail.hasPage = true;
  mail.hasPageOnConnection = true;
  mail.isReset = false;
  mail.hasLatePage = false;
  mail.number = sent.number === undefined ? through.seq : Math.max(mail.number ?? 0, through.seq);
  mail.numberMost = Math.max(mail.numberMost, mail.number);
  mail.reachMost = Math.max(mail.reachMost, mail.number);
  mail.more = page.more;
  mail.isCut = page.retry_after_ms !== undefined;
  mail.owesAgain = false;
  mail.throughs.push(through);
  mail.gapsHeardAt = undefined;
  for (const item of items) {
    const { what, key, seq } = item;
    if (what.kind === "gap") {
      const saved = mail.gapsSaved.get(key);
      if (saved !== undefined) {
        if (sent.receiptAt === mail.lastReceiptAt) mail.gapsOwed.set(key, { gap: saved, at: 0 });
        continue;
      }
      mail.gapHolds.push({ key, seq });
    } else addRow(mail, what);
    const isWaiting = mail.queue.some((other) => other.key === key);
    if (!isStarted(mail, key) && !isWaiting) mail.queue.push(item);
  }
  mail.queue.sort((a, b) => a.seq - b.seq);
}

function itemsOf(page: SessionMailPage, after: number | undefined, gets: Gets): Item[] {
  const isAmongBad = page.copies.some((copy) => gets(copy) !== "message");
  return [
    ...page.gaps.map((gap): Item => {
      const what = { kind: "gap", gap } as const;
      return {
        key: gapKey(gap),
        seq: (after ?? 0) + 0.5,
        what,
        by: "page",
        isAmongBad,
        isForHost: true,
      };
    }),
    ...page.copies.map(
      (copy): Item => ({
        key: copy.message_id,
        seq: Number(copy.seq),
        what: copy,
        by: "page",
        isAmongBad,
        isForHost: gets(copy) !== "nothing",
      })
    ),
  ];
}

/** A copy that the library refuses by itself has its turn like one for the host. */
export function refuseWhatIsDue({ mail, closing }: Known, now: number): void {
  if (closing !== undefined) return;
  while (mail.open.size < MOST_OPEN) {
    const [first] = mail.queue;
    if (first === undefined || first.isForHost || mail.mailbox === undefined) return;
    mail.queue.shift();
    const owed = { seq: first.seq, mailbox: mail.mailbox, at: now, item: first, mayBeOver: false };
    mail.refusalsOwed.set(first.key, owed);
  }
}

/** Nothing more starts once the program ends. That holds for a refusal which got its turn in the same moment. */
export function dropWhatWaits({ mail }: Known, now: number): void {
  mail.queue = [];
  for (const [key, { at }] of mail.refusalsOwed) {
    if (at === now && !mail.words.has(key)) mail.refusalsOwed.delete(key);
  }
}

/** A refusal behind an item that is put off in the same moment waits again, unless it went out already. */
function turnsBack({ mail, refusals }: Known, seq: number, now: number): Item[] {
  return [...mail.refusalsOwed].flatMap(([key, { at, item }]) => {
    if (item === undefined || at !== now || item.seq < seq || refusals.has(key)) return [];
    mail.refusalsOwed.delete(key);
    return [item];
  });
}

/** The host has put an item off. On the same connection it waits in memory, and otherwise a new reading brings it. */
export function putOff(known: Known, key: string, connection: number, now: number): void {
  const { mail } = known;
  const open = mail.open.get(key);
  mail.open.delete(key);
  mail.words.set(key, "not-now");
  const count = (mail.rests.get(key)?.count ?? 0) + 1;
  mail.rests.set(key, { at: now, connection: known.connection ?? 0, count });
  const isPresent = connection === known.connection && !mail.isReset;
  const row = mail.rows.find((one) => one.key === key);
  if (isPresent && open !== undefined) {
    const item = itemOf(open, row?.seq);
    if (item === undefined) return;
    const behind = turnsBack(known, item.seq, now);
    mail.queue = [...mail.queue, item, ...behind].sort((a, b) => a.seq - b.seq);
    return;
  }
  if (known.connection === undefined) return;
  if (!mail.hasPage && known.lanes.mail.open === undefined) return;
  const dropped = mail.queue.filter(({ what }) => what.kind !== "gap").map(({ seq }) => seq);
  mail.reach = Math.max(mail.reach, row?.seq ?? 0, ...dropped);
  mail.reachMost = Math.max(mail.reachMost, open?.seq ?? 0, mail.reach);
  const { hasPage } = mail;
  beginReading(mail);
  mail.hasPage = hasPage;
  mail.isReset = true;
  mail.resetMost = now + REST_MS * LONGER;
}

function itemOf({ give, seq }: OpenGive, number: number | undefined): Item | undefined {
  const { item, key } = give;
  const rest = { by: "page", isAmongBad: false, isForHost: true } as const;
  switch (item.kind) {
    case "gap":
      return { key, seq: seq ?? 0.5, what: { kind: "gap", gap: item.gap }, ...rest };
    case "message":
      return { key, seq: Number(item.mail.seq), what: item.mail, ...rest };
    case "unreadable": {
      const session = SESSION;
      const what = {
        kind: "unreadable",
        session,
        seq: BigInt(number ?? seq ?? 0),
        log_id: "",
        log_seq: 0n,
        message_id: key,
        fault: "",
      } as const;
      return { key, seq: number ?? seq ?? 0, what, ...rest };
    }
  }
}

type OpenGive = NonNullable<ReturnType<Mail["open"]["get"]>>;

/** The last copy before the first one that is not finished, or how far the pages reach. */
export function placeOwed({ mail }: Known): Place | undefined {
  const isDone = (key: string) => mail.words.get(key) === "handled" || mail.refused.has(key);
  const holds = [
    ...[...mail.refusalsOwed.values()]
      .filter((one) => one.mailbox === mail.mailbox)
      .map(({ seq }) => seq),
    ...mail.rows.filter(({ key }) => !isDone(key)).map(({ seq }) => seq),
    ...mail.gapHolds.filter(({ key }) => !mail.gapsSaved.has(key)).map(({ seq }) => seq),
  ];
  const first = Math.min(...holds);
  let place: Place | undefined;
  for (const one of [...mail.throughs, ...mail.rows.filter(({ key }) => isDone(key))]) {
    if (one.seq < first && (place === undefined || one.seq > place.seq)) place = one;
  }
  return place;
}
