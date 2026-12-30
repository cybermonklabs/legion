import {
  decodeSessionLiveCopy,
  NATS_SUBJECT_HEADER,
  parseSessionMailboxSubject,
  type SessionLiveCopy,
  type SessionMailCopy,
} from "@legion/contracts/envoy-native";
import type { RunLiveCopy } from "../client";
import { give, MOST_OPEN } from "./give";
import { nowOf } from "./lanes";
import { hearLog } from "./list";
import { newMailbox } from "./mailbox";
import type { Client } from "./state";

function readLive(client: Client, copy: RunLiveCopy): SessionLiveCopy | undefined {
  const subject = copy.headers.find(([name]) => name === NATS_SUBJECT_HEADER)?.[1] ?? "";
  if (parseSessionMailboxSubject(subject)?.sid !== client.start.session) return undefined;
  try {
    return decodeSessionLiveCopy(client.start.session, copy.headers, copy.body);
  } catch {
    return undefined;
  }
}

function numberOf(
  copy: RunLiveCopy
): { readonly mailbox: string; readonly seq: number } | undefined {
  const header = (name: string) => copy.headers.find(([other]) => other === name)?.[1];
  const [mailbox, seq] = [header("Envoy-Mailbox-Id"), Number(header("Nats-Sequence"))];
  return mailbox === undefined || !Number.isSafeInteger(seq) ? undefined : { mailbox, seq };
}

export function hearLive(client: Client, live: RunLiveCopy, pump: () => void): void {
  const { mail } = client;
  if (live.connection !== client.connection) return;
  const subject = live.headers.find(([name]) => name === NATS_SUBJECT_HEADER)?.[1] ?? "";
  const isOwn = parseSessionMailboxSubject(subject)?.sid === client.start.session;
  const named = isOwn ? numberOf(live) : undefined;
  if (named === undefined) {
    mail.droppedLive += 1;
    return;
  }
  if (mail.mailboxId !== undefined && named.mailbox !== mail.mailboxId) {
    newMailbox(client, named.mailbox);
    return;
  }
  const read = readLive(client, live);
  if (read !== undefined && read.copy.kind !== "gap") hearLog(client, read.copy.log_id);
  if (read === undefined || read.copy.kind === "gap" || !isNext(client, read.copy)) {
    if (client.flaw === "leaves a live copy to the next heartbeat") return;
    mail.reach = Math.max(mail.reach, named.seq);
    const copy = read?.copy;
    if (client.flaw === "gives a later copy first" && copy?.kind === "message") {
      const { message_id: key } = copy;
      const isNew = isReady(client, copy) && !mail.handled.has(key);
      if (isNew) give(client, { key, seq: named.seq, from: "live", item: copy }, pump);
    }
    if (client.flaw === "reads for each live copy") mail.owesReadAt = nowOf(client);
    return;
  }
  const { copy } = read;
  if (client.flaw === "reads for each live copy") mail.owesReadAt = nowOf(client);
  mail.number = named.seq;
  mail.numberMost = Math.max(mail.numberMost, named.seq);
  mail.rows.push({
    seq: named.seq,
    logId: copy.log_id,
    logSeq: Number(copy.log_seq),
    messageId: copy.message_id,
  });
  const key = copy.message_id;
  if (mail.open.has(key) || mail.handled.has(key) || mail.refused.has(key)) return;
  const refusal = mail.refusals.get(key);
  if (refusal !== undefined) {
    refusal.seq = named.seq;
    return;
  }
  give(client, { key, seq: named.seq, from: "live", item: copy }, pump);
}

function isNext(client: Client, copy: SessionMailCopy): boolean {
  const { mail } = client;
  if (copy.before === undefined || copy.list_seq === undefined) return false;
  if (copy.kind === "unreadable" && copy.word === undefined) return false;
  if (client.closing !== undefined) return false;
  if (client.flaw === "leaves a live copy to the next heartbeat") return false;
  const isAfter = mail.number !== undefined && Number(copy.before) === mail.number;
  if (client.flaw === "looks at the number before alone") return isAfter;
  return isAfter && isReady(client, copy);
}

function isReady({ mail, list }: Client, copy: SessionMailCopy): boolean {
  const { threshold } = list;
  return (
    mail.hasPage &&
    !mail.isReset &&
    mail.queue.length === 0 &&
    !mail.more &&
    !mail.isCut &&
    mail.open.size < MOST_OPEN &&
    threshold !== undefined &&
    threshold.logId === copy.log_id &&
    (copy.list_seq ?? 0n) >= threshold.seq
  );
}
