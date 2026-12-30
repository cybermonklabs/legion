import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import type { Call } from "../events";
import { canSee } from "../service";
import type { AnswerEvent, Facts } from "./facts";
import { isWaiting, type Known, type SentWith } from "./known";
import { changeOf, hearList, hearListState } from "./known-list";
import { hearKnown, hearMailbox, hearPage, isUsable, placeOf } from "./known-mail";
import { answers, answersNothing, LONGER, mayWait, pauseOf, refuses } from "./lanes";

/** Takes in the first answer to a call, or that it had none. */
export function takeAnswer(
  facts: Facts,
  known: Known,
  { call, answered }: AnswerEvent,
  now: number
): void {
  if (known.heard.has(call.id)) {
    takeSecond(facts, known, call, answered);
    return;
  }
  known.heard.add(call.id);
  const { mail, list } = known;
  const lane = facts.laneOf(known, call);
  const isLate = lane.open?.id !== call.id;
  const sent = known.sent.get(call.id);
  if (answered === undefined || sent === undefined) {
    answersNothing(lane, call, now);
    return;
  }
  const { answer } = answered;
  if ("refusal" in answer) {
    const { refusal } = answer;
    if ("mailbox_id" in refusal && refusal.mailbox_id !== undefined) {
      if (isLate) return;
      answers(lane, call);
      hearMailbox(known, refusal.mailbox_id);
      return;
    }
    if (refusal.code === "no_list") {
      answersNothing(lane, call, now);
      if (!isLate) list.holdsReads = true;
      return;
    }
    if (refusal.code === "list_too_large") {
      list.tries.clear();
      answers(lane, call);
      noteTooLarge(known, call);
      return;
    }
    if (isLate) {
      if (refusal.code === "unavailable") mayWait(lane, refusal.retry_after_ms ?? 0, now);
      return;
    }
    refuses(lane, call, refusal, now);
    return;
  }
  switch (answered.verb) {
    case "heartbeat": {
      if (!("result" in answered.answer)) return;
      const { mail: heard } = answered.answer.result;
      if (!isLate) answers(lane, call);
      if (heard?.state === "unknown" && !isLate) {
        refuses(lane, call, { code: "unavailable", retry_after_ms: heard.retry_after_ms }, now);
      }
      if (heard?.state !== "known") return;
      hearKnown(known, heard, call.at, isLate);
      if (!isLate) hearListState(known, heard, call.at);
      return;
    }
    case "list": {
      if (!("result" in answered.answer) || call.verb !== "list") return;
      if (!list.tries.has(call.id)) return;
      list.tries.clear();
      lane.open = undefined;
      answers(lane, call);
      const wasRecovering = list.recovery !== undefined;
      hearList(known, call, sent, answered.answer.result, now);
      const isStored = answered.answer.result.status === "stored";
      const isStart = "start" in call.request && call.request.start;
      if (!isStored || !(wasRecovering || (isStart && facts.truth.host.listWasAsked))) return;
      mail.owesAgain = true;
      mail.countsFrom = facts.turn;
      return;
    }
    case "mail": {
      if (!("result" in answered.answer)) return;
      const page = answered.answer.result;
      if (!isUsable(page, sent)) {
        answersNothing(lane, call, now);
        return;
      }
      if (!isLate) answers(lane, call);
      const isDropped = list.recovery !== undefined || sent.turn < mail.countsFrom;
      notePassed(facts, page.mailbox_id, page.copies, sent, page.through, call.context);
      hearPage(known, page, sent, isLate, isDropped, facts.gets);
      if (page.retry_after_ms !== undefined && !isLate) {
        refuses(lane, call, { code: "unavailable", retry_after_ms: page.retry_after_ms }, now);
      }
      return;
    }
    case "receipt": {
      if (!("result" in answered.answer) || call.verb !== "receipt") return;
      if (!isLate) answers(lane, call);
      const { gaps, handled, mailbox_id, places } = call.request;
      if (!isLate) mail.lastReceiptAt = now;
      for (const gap of gaps) {
        for (const [key, owed] of mail.gapsOwed) {
          const { since, kind, last_lost } = owed.gap;
          if (since === gap.since && kind === gap.kind && last_lost === gap.last_lost) {
            mail.gapsOwed.delete(key);
          }
        }
      }
      if (mail.newest !== undefined && mail.newest.key === handled?.message_id) {
        mail.newest.isConfirmed = true;
      }
      const shown = [...answered.answer.result.places.values()][0];
      if (mailbox_id !== mail.mailbox || shown === undefined) return;
      mail.answered = placeOf(shown);
      const named = [...places.values()][0];
      if (named === undefined || shown.seq >= named.seq) {
        mail.repairs = 0;
        mail.repairMost = 0;
        return;
      }
      mail.repairMost = now + pauseOf(mail.repairs) * LONGER;
      mail.repairs += 1;
      return;
    }
    case "refuse": {
      if (!isLate) answers(lane, call);
      if (call.verb !== "refuse") return;
      const key = facts.keyAt(call.request.mailbox_id, Number(call.request.seq));
      if (key === undefined) return;
      facts.refusedInRun.add(key);
      if (call.request.mailbox_id !== mail.mailbox) return;
      const owed = mail.refusalsOwed.get(key);
      if (isLate && owed !== undefined) {
        owed.mayBeOver = true;
        return;
      }
      if (!isLate) mail.refused.add(key);
      mail.refusalsOwed.delete(key);
      return;
    }
  }
}

function noteTooLarge({ list }: Known, call: Call): void {
  const request = call.verb === "list" ? changeOf(call) : undefined;
  const carried = new Set([...(request?.add ?? []), ...(request?.remove ?? [])]);
  const wishes = list.wishes.filter((one) => isWaiting(one) && carried.has(one.change.topic));
  const [only] = wishes;
  if (only !== undefined && wishes.length === 1) only.isTooLarge = true;
}

function takeSecond(
  facts: Facts,
  known: Known,
  call: Call,
  answered: AnswerEvent["answered"]
): void {
  if (answered === undefined) return;
  const { answer } = answered;
  if ("refusal" in answer) {
    const wait = answer.refusal.retry_after_ms ?? 0;
    facts.laneOf(known, call).secondUntil = facts.now() + wait * LONGER;
    return;
  }
  if (answered.verb !== "mail" || !("result" in answered.answer)) return;
  for (const { message_id } of answered.answer.result.copies) facts.broughtTwice.add(message_id);
}

function notePassed(
  facts: Facts,
  mailbox: string,
  copies: readonly SessionMailCopy[],
  sent: SentWith,
  through: ReadonlyMap<string, { readonly seq: bigint }>,
  context: string
): void {
  const { service } = facts.truth;
  const { mailboxes } = service.stores;
  if (mailboxes.id !== mailbox) return;
  const to = Number([...through.values()][0]?.seq ?? 0n);
  const given = new Set(copies.map(({ message_id }) => message_id));
  for (const { seq, message } of mailboxes.copies) {
    if (message === undefined || seq <= (sent.number ?? 0) || seq > to) continue;
    const { messageId, project } = message;
    if (given.has(messageId)) continue;
    facts.passed.add(messageId);
    if (!canSee(service, context, project)) facts.hidden.add(messageId);
  }
}
