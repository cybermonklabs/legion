import {
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  type SessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import {
  drawn,
  hasCome,
  isFree,
  isTaken,
  noTrouble,
  nowOf,
  refusedBy,
  requestId,
  send,
  trouble,
} from "./lanes";
import { newMailbox } from "./mailbox";
import { ownPlace, placeFrom, trim } from "./place";
import type { Client, Place, Refusal } from "./state";

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];

function isPlaceOwed({ mail }: Client, place: Place | undefined): boolean {
  return place !== undefined && (mail.answered === undefined || place.seq > mail.answered.seq);
}

/** Whether something is handled or saved that no answered receipt names. */
export function owesReceipt(client: Client): boolean {
  const { mail } = client;
  const isNew = mail.newest !== undefined && !mail.newest.isConfirmed;
  return isNew || mail.gapsOwed.size > 0 || (mail.hasPage && isPlaceOwed(client, ownPlace(client)));
}

function textOf(client: Client, id: string, place: Place | undefined): SessionReceiptRequest {
  const { mail, start, flaw } = client;
  const { newest } = mail;
  const isNamed = newest !== undefined && !newest.isConfirmed;
  const logId = client.list.at?.logId ?? place?.logId ?? "log";
  const atPlace = mail.rows.find(({ seq }) => seq === place?.seq);
  const named = flaw === "names the place as handled" ? (atPlace ?? newest) : newest;
  return {
    request_id: id,
    mailbox_id: mail.mailboxId ?? "",
    log_id: logId,
    places: new Map(
      place === undefined
        ? []
        : [
            [
              start.session,
              { seq: BigInt(place.seq), log_id: place.logId, log_seq: BigInt(place.logSeq) },
            ],
          ]
    ),
    handled:
      isNamed && named !== undefined
        ? { log_id: named.logId, log_seq: BigInt(named.logSeq), message_id: named.messageId }
        : null,
    gaps: [...mail.gapsOwed.values()].map(({ open_start: _, ...gap }) => gap),
    given_again: [],
  };
}

export function confirm(client: Client, pump: () => void): void {
  const { mail, lanes, flaw } = client;
  if (client.connection === undefined || mail.mailboxId === undefined || !owesReceipt(client))
    return;
  if (!mail.hasPage && flaw !== "sends the waiting receipt at once") return;
  const isEager = flaw === "sends a receipt for each copy";
  if (isEager) lanes.receipt.open = undefined;
  if (!isFree(client, lanes.receipt)) return;
  const place = ownPlace(client);
  const isNew = place !== undefined && place.seq > mail.sentHighest;
  const hasOther =
    mail.gapsOwed.size > 0 || (mail.newest !== undefined && !mail.newest.isConfirmed);
  if (!isNew && !hasOther && !hasCome(client, mail.repairUntil)) return;
  if (flaw === "waits with the receipt until the next copy" && mail.open.size === 0) return;
  const id = requestId(client);
  const request = textOf(client, id, place);
  const { newest } = mail;
  mail.sentHighest = Math.max(mail.sentHighest, place?.seq ?? 0);
  const hear = (text: string): boolean => {
    const isRead = hearReceipt(client, text, request);
    if (isRead && newest !== undefined && mail.isReceiptGood) newest.isConfirmed = true;
    if (isRead && mail.isReceiptGood) noTrouble(client, "receipt");
    else trouble(client, "receipt");
    return isRead;
  };
  const options = { takesLate: false, pump, trouble: "receipt" };
  send(client, lanes.receipt, encodeSessionReceiptRequest(request), id, options, hear);
}

function hearReceipt(client: Client, text: string, request: SessionReceiptRequest): boolean {
  const { mail, lanes } = client;
  mail.isReceiptGood = false;
  let answer: ReturnType<typeof decodeSessionReceiptAnswer>;
  try {
    answer = decodeSessionReceiptAnswer(text);
  } catch {
    return false;
  }
  if ("refusal" in answer) {
    const { refusal } = answer;
    if (refusal.code === "other_mailbox" && refusal.mailbox_id !== undefined) {
      newMailbox(client, refusal.mailbox_id);
    } else refusedBy(client, lanes.receipt, refusal);
    return true;
  }
  isTaken(client, lanes.receipt);
  mail.isReceiptGood = true;
  mail.lastReceiptAt = nowOf(client);
  for (const gap of request.gaps) {
    for (const [key, owed] of mail.gapsOwed) {
      if (owed.since === gap.since && owed.kind === gap.kind && owed.last_lost === gap.last_lost) {
        mail.gapsOwed.delete(key);
      }
    }
  }
  if (request.mailbox_id !== mail.mailboxId) return true;
  const place = answer.result.places.get(client.start.session);
  if (place === undefined) return true;
  const before = mail.answered?.seq;
  mail.answered = placeFrom(place);
  if (mail.answered.seq !== before) mail.placeMovedAt = nowOf(client);
  const sent = request.places.get(client.start.session);
  if (sent !== undefined && place.seq < sent.seq) {
    const wait = PAUSES_MS[Math.min(mail.repairStep, PAUSES_MS.length - 1)] ?? 0;
    mail.repairStep += 1;
    mail.repairUntil = nowOf(client) + drawn(client, wait);
  } else {
    mail.repairStep = 0;
    mail.repairUntil = 0;
  }
  trim(client, Math.min(mail.answered.seq, ownPlace(client)?.seq ?? 0));
  return true;
}

export function owesRefusal({ mail }: Client): boolean {
  return mail.refusals.size > 0;
}

/** Each refusal goes by itself, with its own pauses, and the copy is done once it has an answer. */
export function refuseOn(client: Client, pump: () => void): void {
  const { mail } = client;
  const { mailboxId, hasPage } = mail;
  if (client.connection === undefined || mailboxId === undefined || !hasPage) return;
  if (client.flaw === "never refuses") return;
  for (const refusal of mail.refusals.values()) sendRefusal(client, refusal, mailboxId, pump);
}

function sendRefusal(client: Client, refusal: Refusal, mailbox: string, pump: () => void): void {
  const { mail, start } = client;
  const { lane, messageId, reason, seq } = refusal;
  if (seq === undefined || !isFree(client, lane)) return;
  const id = requestId(client);
  const body = encodeSessionRefuseRequest({
    request_id: id,
    mailbox_id: mailbox,
    session: start.session,
    seq: BigInt(seq),
    reason,
  });
  const what = `refusal ${messageId}`;
  send(client, lane, body, id, { takesLate: false, pump, trouble: what }, (text) => {
    let answer: ReturnType<typeof decodeSessionRefuseAnswer>;
    try {
      answer = decodeSessionRefuseAnswer(text);
    } catch {
      trouble(client, what);
      return false;
    }
    if ("refusal" in answer) {
      const { code, mailbox_id } = answer.refusal;
      if (code === "other_mailbox" && mailbox_id !== undefined) newMailbox(client, mailbox_id);
      else {
        refusedBy(client, lane, answer.refusal);
        trouble(client, what);
      }
      return true;
    }
    isTaken(client, lane);
    if (client.flaw === "waits for refused for ever" && answer.result.status === "not_here") {
      return false;
    }
    if (mail.mailboxId !== mailbox) return true;
    mail.refusals.delete(messageId);
    mail.refused.add(messageId);
    noTrouble(client, what);
    return true;
  });
}
