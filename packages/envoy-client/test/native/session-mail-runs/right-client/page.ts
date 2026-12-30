import {
  decodeSessionMailAnswer,
  encodeSessionMailRequest,
  type SessionMailCopy,
  type SessionMailPage,
} from "@legion/contracts/envoy-native";
import type { ReadReason } from "../client";
import { gapKey } from "../host";
import { MOST_OPEN } from "./give";
import {
  hasCome,
  isFree,
  isTaken,
  nameWait,
  noTrouble,
  nowOf,
  refusedBy,
  requestId,
  send,
  trouble,
} from "./lanes";
import { isSigningIn } from "./list";
import { newMailbox } from "./mailbox";
import { placeFrom } from "./place";
import { owesReceipt } from "./receipt";
import { hasOpenMarkGap } from "./recovery";
import type { Client, Place, Queued } from "./state";

function reasonToRead(client: Client): ReadReason | undefined {
  const { mail } = client;
  if (mail.isReset) return hasCome(client, mail.readNotBefore) ? "put off" : undefined;
  if (!mail.hasPage) return "first page";
  if (mail.queue.length > 0 || mail.open.size >= MOST_OPEN) return undefined;
  if (mail.isCut) return "again";
  if (mail.more) return "more";
  if (mail.reach > (mail.number ?? 0)) return "higher number";
  if (mail.gapsHeardAt !== undefined) return "gap";
  return mail.owesReadAt === undefined ? undefined : "again";
}

function mayRead(client: Client): boolean {
  const { mail, lanes, closing, flaw } = client;
  if (client.connection === undefined || lanes.mail.open !== undefined) return false;
  if (closing !== undefined && (mail.hasPage || !owesReceipt(client))) return false;
  if (isSigningIn(client) && flaw !== "reads first") return false;
  if (flaw === "waits for the next heartbeat" && mail.hasPage) {
    return lanes.heartbeat.open !== undefined && isFree(client, lanes.mail);
  }
  return isFree(client, lanes.mail);
}

export function readOn(client: Client, pump: () => void): void {
  const { mail, lanes, flaw } = client;
  if (!mayRead(client)) return;
  const reason = reasonToRead(client);
  if (reason === undefined) return;
  mail.reads[reason] = (mail.reads[reason] ?? 0) + 1;
  const { session } = client.start;
  const { number, reading, mailboxId } = mail;
  const isAhead = flaw === "asks from the highest number that it has heard of";
  const from = isAhead ? mail.reach : number;
  const after = new Map(
    number === undefined || from === undefined ? [] : [[session, BigInt(from)]]
  );
  const isHigher = mail.reach > (number ?? 0) && flaw !== "reads without reach";
  const isGreedy = flaw === "reaches for more than it has heard of";
  const id = requestId(client);
  const body = encodeSessionMailRequest({
    request_id: id,
    ...(mailboxId === undefined ? {} : { mailbox_id: mailboxId }),
    after,
    ...(isHigher ? { reach: BigInt(mail.reach + (isGreedy ? 1 : 0)) } : {}),
  });
  const read = { reading, after: number, at: nowOf(client), lastReceiptAt: mail.lastReceiptAt };
  const hear = (text: string): boolean => {
    const heard = hearPage(client, text, read);
    if (heard === "page") noTrouble(client, "mail");
    else trouble(client, "mail");
    return heard !== "unreadable";
  };
  send(client, lanes.mail, body, id, { takesLate: false, pump, trouble: "mail" }, hear);
}

interface Sent {
  readonly reading: number;
  readonly after: number | undefined;
  readonly at: number;
  readonly lastReceiptAt: number;
}

function hearPage(client: Client, text: string, read: Sent): "page" | "refused" | "unreadable" {
  const { mail, lanes } = client;
  let page: SessionMailPage;
  try {
    const answer = decodeSessionMailAnswer(text);
    if ("refusal" in answer) return hearRefusal(client, answer.refusal);
    page = answer.result;
  } catch {
    return "unreadable";
  }
  isTaken(client, lanes.mail);
  if (client.list.recovery !== undefined || read.at < client.list.readsCountFrom) return "page";
  const isMine = mail.reading === read.reading;
  newMailbox(client, page.mailbox_id);
  if (!isMine) return "page";
  const own = page.through.get(client.start.session);
  if (own === undefined) return "unreadable";
  if (page.more && read.after !== undefined && Number(own.seq) <= read.after) return "unreadable";
  const isBad = page.copies.some(readsBadly);
  if (client.flaw === "takes the whole page for unreadable" && isBad) return "unreadable";
  takePage(client, page, placeFrom(own), read);
  return "page";
}

function readsBadly(copy: SessionMailCopy): boolean {
  return (
    copy.kind === "unreadable" ||
    copy.kind === "newer_format" ||
    ("body" in copy && copy.body === "{")
  );
}

function hearRefusal(
  client: Client,
  refusal: { readonly code: string; readonly mailbox_id?: string; readonly retry_after_ms?: number }
): "refused" | "unreadable" {
  if (refusal.code === "other_mailbox" && refusal.mailbox_id !== undefined) {
    newMailbox(client, refusal.mailbox_id);
    return "refused";
  }
  if (refusal.code === "no_list") {
    client.list.isWanted = true;
    client.list.holdsReads = true;
    return "unreadable";
  }
  refusedBy(client, client.lanes.mail, refusal);
  return "refused";
}

function takePage(client: Client, page: SessionMailPage, through: Place, read: Sent): void {
  const { mail, outside } = client;
  const { after } = read;
  const numberBefore = mail.numberMost;
  const handled = page.host_handled;
  if (!mail.toldLast && handled !== undefined && mail.highestGiven === 0) {
    outside.tell({ kind: "last-handled", messageId: handled.message_id });
  }
  mail.toldLast = true;
  if (client.flaw === "takes all up to the last handled message for done") {
    const { log_seq: last = 0n } = handled ?? {};
    for (const one of page.copies) if (one.log_seq <= last) mail.handled.add(one.message_id);
  }
  if (!mail.hasPage || mail.isReset) {
    mail.rows = mail.rows.filter(({ messageId }) => mail.open.has(messageId));
    mail.throughs = [];
    mail.gapHolds = [];
    if (hasOpenMarkGap(client)) client.list.isMarkOver = false;
    client.list.markGaps.clear();
  }
  mail.hasPage = true;
  mail.isReset = false;
  mail.number = after === undefined ? through.seq : Math.max(mail.number ?? 0, through.seq);
  if ((mail.gapsHeardAt ?? 0) <= read.at || page.gaps.length > 0) mail.gapsHeardAt = undefined;
  if ((mail.owesReadAt ?? 0) <= read.at) mail.owesReadAt = undefined;
  mail.throughs.push(through);
  mail.more = page.more;
  mail.isCut = page.retry_after_ms !== undefined;
  if (page.retry_after_ms !== undefined) nameWait(client, client.lanes.mail, page.retry_after_ms);
  for (const gap of page.gaps) queueGap(client, gap, (after ?? 0) + 0.5, read.lastReceiptAt);
  for (const copy of page.copies) queueCopy(client, copy, numberBefore);
  mail.numberMost = Math.max(mail.numberMost, mail.number);
  if (client.list.hasMark && isPastGaps(page, through.seq, after)) client.list.isMarkOver = true;
}

function isPastGaps(page: SessionMailPage, through: number, after: number | undefined): boolean {
  if (page.copies.length > 0) return true;
  if (after !== undefined && through > after) return true;
  return !page.more && page.retry_after_ms === undefined;
}

function queueGap(
  client: Client,
  gap: SessionMailPage["gaps"][number],
  seq: number,
  receiptAt: number
): void {
  const { mail } = client;
  const key = gapKey(gap);
  if (mail.gapsSaved.has(key)) {
    if (receiptAt === mail.lastReceiptAt) mail.gapsOwed.set(key, gap);
    return;
  }
  mail.gapHolds.push({ key, seq });
  client.list.markGaps.add(key);
  const isKnown = mail.open.has(key) || mail.queue.some((other) => other.key === key);
  if (!isKnown) mail.queue.push({ key, seq, from: "page", item: { kind: "gap", gap } });
}

function queueCopy(client: Client, copy: SessionMailCopy, numberBefore: number): void {
  const { mail } = client;
  const seq = Number(copy.seq);
  const key = copy.message_id;
  if (!mail.rows.some((row) => row.seq === seq)) {
    mail.rows.push({ seq, logId: copy.log_id, logSeq: Number(copy.log_seq), messageId: key });
  }
  if (client.flaw === "names the last buffered copy") {
    mail.highestGiven = Math.max(mail.highestGiven, seq);
  }
  const refusal = mail.refusals.get(key);
  if (refusal !== undefined) refusal.seq = seq;
  const isDone = mail.handled.has(key) || mail.refused.has(key) || refusal !== undefined;
  if (isDone || mail.open.has(key)) {
    if (mail.open.has(key) || mail.handled.has(key)) {
      mail.highestGiven = Math.max(mail.highestGiven, seq);
    }
    return;
  }
  const isPassed =
    client.flaw === "takes all below its number for handled" ||
    (client.flaw === "takes what was hidden before for handled" &&
      client.rights.context !== client.start.rights.context);
  if (isPassed && seq <= numberBefore) {
    mail.handled.add(key);
    return;
  }
  const queued: Queued = { key, seq, from: "page", item: copy };
  if (!mail.queue.some((other) => other.key === key)) mail.queue.push(queued);
}
