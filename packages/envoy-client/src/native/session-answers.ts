import type {
  SessionCallRefusal,
  SessionListResult,
  SessionMailPage,
  SessionPlaces,
} from "@legion/contracts/envoy-native";
import {
  type Follows,
  isListHeldBack,
  isListWanted,
  isPassive,
  type ListCall,
  signInForRead,
  withoutTry,
} from "./follows";
import { confirmGiven } from "./given-again";
import { takeAnswer, withNamed } from "./list-answer";
import { isQuestion, NO_LIST_ROW, rowAnswered, rowTooLarge, withOwnStart } from "./list-row";
import { acknowledge, complete, giveUpRead, isReadHeard, outdateReads } from "./mailbox";
import { acknowledgeOthers, allOf, inEach, nowRead, storeOf } from "./other-mailboxes";
import { endAnswered, lateSignIn } from "./session-ends";
import { confirmRoom, hearRoom } from "./session-full-record";
import { holdOwnMail, leaveMailboxes, restore } from "./session-moves";
import { pageAnswered } from "./session-page";
import { answer as refusalAnswered } from "./session-refusals";
import {
  defer,
  fit,
  hearElsewhere,
  hearHere,
  isPast,
  paceOf,
  paceTo,
  settle,
  settleRead,
  tellUnfit,
} from "./session-settle";
import {
  type Attempt,
  drop,
  lane,
  namingOf,
  outdate,
  type Session,
  type SessionAnswer,
  type Turn,
  update,
} from "./session-state";
import {
  answered,
  blocked,
  heard,
  isClosed,
  named,
  opened,
  overtaken,
  readAtOnce,
  refusedAgain,
  unmoved,
} from "./session-waits";

function attemptOf(turn: Turn, call: number): Attempt | undefined {
  const attempt = turn.state.attempts.find((entry) => entry.call === call);
  if (attempt?.kind !== "mail" || isReadHeard(turn.state.mailbox, attempt.read, turn.now))
    return attempt;
  drop(turn, call);
  return undefined;
}

export function malformed(turn: Turn, call: number): void {
  const attempt = attemptOf(turn, call);
  if (attempt !== undefined) defer(turn, attempt, paceOf(turn, attempt));
}

const isAbandoned = ({ follows: { debts } }: Session, attempt: Attempt): boolean =>
  attempt.kind === "list" &&
  (["start", "rights"] as const).some(
    (debt) => debts[debt] !== undefined && debts[debt] !== attempt.list.debts[debt]
  );

function refused(turn: Turn, attempt: Attempt, refusal: SessionCallRefusal): void {
  if (refusal.mailbox_id !== undefined && attempt.kind !== "list" && attempt.kind !== "end") {
    const naming = namingOf(attempt);
    if (naming === undefined || naming.store === refusal.mailbox_id) {
      defer(turn, attempt, paceOf(turn, attempt));
      return;
    }
    hearElsewhere(turn, attempt.call, naming, refusal.mailbox_id);
    if (attempt.kind === "mail") {
      settleRead(turn, attempt, false);
      update(turn, { mailbox: giveUpRead(turn.state.mailbox, attempt.read) });
    }
    if (attempt.kind === "refuse") {
      drop(turn, attempt.call);
      if (!attempt.isRepeated) paceTo(turn, attempt, opened(paceOf(turn, attempt), turn.now));
    }
    restore(turn, refusal.mailbox_id, attempt.pages);
    if (attempt.kind === "receipt") settle(turn, "receipt", attempt.call);
    return;
  }
  if (refusal.code === "list_too_large" && attempt.kind === "list") {
    const follows = takeAnswer(
      turn.state.follows,
      attempt.list,
      "list_too_large",
      turn.now,
      turn.random,
      undefined
    );
    if (follows === turn.state.follows) {
      if (attempt.list.version === follows.version) defer(turn, attempt, paceOf(turn, attempt));
      else settle(turn, "list", lastTry(turn, attempt));
      return;
    }
    const row = rowTooLarge(turn.state.listRow, attempt.list);
    update(turn, { follows, listRow: isRowOver(follows) ? NO_LIST_ROW : row });
    settle(turn, "list", Infinity);
    return;
  }
  const isWait = refusal.retry_after_ms !== undefined;
  if (!isWait && attempt.kind === "list")
    update(turn, { follows: withoutTry(turn.state.follows, attempt.list) });
  const { lanes, mailbox } = turn.state;
  const endedFrom = refusal.code === "no_list" ? mailbox.endedFrom : mailbox.readsFrom;
  const isEnded = attempt.kind === "mail" && isPast(mailbox, attempt.read, endedFrom);
  const isReadOver = attempt.kind === "mail" && attempt.read.moment <= mailbox.pagedFrom;
  if (isWait ? isReadOver : isEnded || isAbandoned(turn.state, attempt)) {
    if (attempt.kind === "list") tellUnfit(turn, "list");
    defer(turn, attempt, paceOf(turn, attempt));
    return;
  }
  const isLeft = (namingOf(attempt)?.store ?? mailbox.store) !== mailbox.store;
  const isFromBefore = attempt.kind === "mail" && attempt.read.moment <= mailbox.endedFrom;
  const next = isFromBefore ? readAtOnce(lanes.mail, turn.now, isLeft) : undefined;
  if (refusal.code === "no_list" && attempt.kind === "mail") {
    const { follows, listRow } = turn.state;
    const asked = signInForRead(follows);
    update(turn, {
      follows: asked,
      listRow: withOwnStart(listRow, follows.debts, asked.debts),
      ...inEach(turn.state, outdateReads),
    });
    defer(turn, attempt, next ?? refusedAgain(lanes.mail, attempt.call, turn.now, turn.random));
    return;
  }
  if (attempt.kind === "end") {
    if (isWait) {
      defer(turn, attempt, turn.state.lanes.end);
      return;
    }
    tellUnfit(turn, "list");
    endAnswered(turn);
    return;
  }
  if (isWait) {
    defer(
      turn,
      attempt,
      named(paceOf(turn, attempt), refusal.retry_after_ms, turn.now, turn.random)
    );
    return;
  }
  if (attempt.isRepeated) {
    defer(turn, attempt, paceOf(turn, attempt));
    return;
  }
  if (isFromBefore || isLeft) {
    const pace = paceOf(turn, attempt);
    defer(turn, attempt, next ?? (isLeft ? opened(pace, turn.now) : pace));
    return;
  }
  tellUnfit(turn, attempt.kind);
  defer(turn, attempt, blocked(paceOf(turn, attempt)));
}

function hearPast(turn: Turn, call: number, answer: SessionAnswer): void {
  const past = turn.state.past.get(call);
  if (past === undefined || turn.now >= past.until) return;
  const { attempt } = past;
  const ms = "refusal" in answer ? answer.refusal.retry_after_ms : undefined;
  if ((attempt.kind === "refuse" || attempt.kind === "receipt") && ms !== undefined)
    defer(turn, attempt, named(paceOf(turn, attempt), ms, turn.now, turn.random));
  if (attempt.kind === "list" && "result" in answer) {
    const result = answer.result as SessionListResult;
    const { end } = turn.state;
    if (end?.sent && !end.awaitsHost) lateSignIn(turn, call, result);
    else update(turn, { follows: withNamed(turn.state.follows, attempt.list, result) });
  }
  const naming = namingOf(attempt);
  const { mailbox_id = undefined } =
    "refusal" in answer ? answer.refusal : "mailbox_id" in answer.result ? answer.result : {};
  if (mailbox_id === undefined || mailbox_id === naming?.store) return;
  hearElsewhere(turn, call, naming, mailbox_id);
  restore(turn, mailbox_id, attempt.pages);
}

export function answer(turn: Turn, call: number, answer: SessionAnswer): void {
  hearRoom(turn, call, answer);
  const attempt = attemptOf(turn, call);
  if (attempt === undefined) {
    hearPast(turn, call, answer);
    return;
  }
  if (turn.state.end?.sent && attempt.kind !== "end") {
    drop(turn, call);
    return;
  }
  if ("refusal" in answer) {
    refused(turn, attempt, answer.refusal);
    return;
  }
  switch (attempt.kind) {
    case "end":
      if ("status" in answer.result && answer.result.status === "ended") endAnswered(turn);
      else malformed(turn, call);
      return;
    case "list":
      listAnswered(turn, attempt, answer.result as SessionListResult);
      return;
    case "mail":
      pageAnswered(turn, attempt, answer.result as SessionMailPage);
      return;
    case "receipt":
      receiptAnswered(turn, attempt, answer.result as SessionPlaces);
      return;
    case "refuse":
      refusalDone(turn, attempt);
      return;
  }
}

function lastTry({ state }: Turn, { call, list }: Extract<Attempt, { kind: "list" }>): number {
  const tries = state.attempts.flatMap((one) =>
    one.kind === "list" && one.list.version === list.version ? [one.call] : []
  );
  return Math.max(call, ...tries);
}

const isOtherStart = (attempt: Attempt, { debts }: ListCall): boolean =>
  attempt.kind === "list" && attempt.list.start && attempt.list.debts.start !== debts.start;

const isRowOver = (follows: Follows): boolean =>
  !isListWanted(follows) &&
  !isListHeldBack(follows) &&
  !follows.news.some(({ news }) => news.takenOff.length + news.takenOn.length > 0);

function listAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "list" }>,
  result: SessionListResult
): void {
  const { call, list } = attempt;
  if (!["stored", "changed", "no_list"].includes(result.status)) {
    malformed(turn, call);
    return;
  }
  const { saving } = turn.state;
  const follows = takeAnswer(
    turn.state.follows,
    attempt.list,
    result,
    turn.now,
    turn.random,
    saving?.until === undefined ? saving?.id : undefined
  );
  const isNew = follows.answeredCall !== turn.state.follows.answeredCall;
  const isLost = result.status === "no_list";
  const { list: before } = turn.state.lanes;
  if (isNew) outdate(turn, (one) => isOtherStart(one, list));
  settle(turn, "list", isNew ? Infinity : lastTry(turn, attempt));
  update(turn, {
    follows,
    saving: follows.news.some(({ id }) => id === saving?.id) ? saving : undefined,
  });
  if (!isNew) return;
  if (isLost) owesRead(turn);
  fit(turn, "list");
  const row = rowAnswered(turn.state.listRow, list, result, turn);
  update(turn, { listRow: isRowOver(follows) ? NO_LIST_ROW : row });
  const wholeTries = isLost && list.whole ? turn.state.wholeTries + 1 : 0;
  update(turn, { wholeTries });
  if (wholeTries > 0) {
    const pace = overtaken(turn.state.lanes.list, wholeTries, turn.now, turn.random);
    lane(turn, "list", unmoved(before, pace, turn.now));
  }
  if (result.status === "changed" && !isQuestion(list) && !isPassive(follows, turn.now)) {
    const changedTries = turn.state.changedTries + 1;
    update(turn, { changedTries });
    lane(turn, "list", overtaken(turn.state.lanes.list, changedTries, turn.now, turn.random));
  }
  if (isLost && !list.start) update(turn, { lost: { tries: turn.state.lost.tries + 1 } });
  if (result.status !== "stored") return;
  if (list.start || list.debts.rights !== undefined) update(turn, { hasSignedIn: true });
  if ([...(result.replaced?.values() ?? [])].some(({ status }) => status === "taken"))
    holdOwnMail(turn);
  const { topics: put = [] } = result.later ?? {};
  const isStep = list.changes.some(({ topic }) => !list.whole || !put.includes(topic));
  if (isStep || follows.changes.size === 0) update(turn, { changedTries: 0, lost: { tries: 0 } });
  const { tries, pace = overtaken({}, tries, turn.now, turn.random) } = turn.state.lost;
  update(turn, { lost: { tries, pace } });
  if (!turn.state.ready) {
    update(turn, { ready: true });
    turn.acts.push({ kind: "ready" });
  }
}

function owesRead(turn: Turn): void {
  const { attempts, lanes, mailbox } = turn.state;
  update(turn, inEach(turn.state, outdateReads));
  if (attempts.some((open) => open.kind === "mail" && open.read.moment === mailbox.reads)) return;
  lane(turn, "mail", readAtOnce(lanes.mail, turn.now) ?? lanes.mail);
}

function receiptAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "receipt" }>,
  result: SessionPlaces
): void {
  const { call, request, words } = attempt;
  if (result.mailbox_id !== request.mailbox_id) {
    hearElsewhere(turn, call, namingOf(attempt), result.mailbox_id);
    restore(turn, result.mailbox_id, attempt.pages);
    settle(turn, "receipt", call);
    return;
  }
  hearHere(turn, { kind: "receipt", store: result.mailbox_id });
  const spot = result.places.get(turn.state.name) ??
    turn.state.mailbox.answered ?? { seq: 0n, log_seq: 0n, log_id: result.log_id };
  const before = new Map(allOf(turn.state).map((one) => [one.session, one.answered?.seq ?? 0n]));
  const mailbox = acknowledge(confirmRoom(turn.state, request), request, spot, turn.now);
  const isOfPresent = mailbox.store === result.mailbox_id;
  const known = { mailbox, others: turn.state.others };
  const next = isOfPresent ? acknowledgeOthers(known, request, result.places, turn.now) : known;
  const { again, calls } = turn.state;
  update(turn, {
    ...next,
    ...(isOfPresent ? { again: confirmGiven(again, request.given_again, calls) } : {}),
    handledAnswered: request.handled ?? turn.state.handledAnswered,
    receipts: turn.state.receipts + 1,
    movedAt: allOf(next).some((one) => (one.answered?.seq ?? 0n) > (before.get(one.session) ?? 0n))
      ? turn.now
      : turn.state.movedAt,
  });
  const isLower = allOf(turn.state).some(({ session, sentPlace = 0n }) => {
    const seq = session === turn.state.name ? spot.seq : result.places.get(session)?.seq;
    return seq !== undefined && seq < sentPlace;
  });
  if (isOfPresent) hearRead(turn, result.places.keys(), words);
  settle(turn, "receipt", call, !isLower);
  const pace = turn.state.lanes.receipt;
  const isOpen = turn.state.attempts.some(({ kind }) => kind === "receipt");
  if (isLower && isClosed(pace, turn.now)) lane(turn, "receipt", answered(pace, turn.now));
  else if (isLower)
    lane(turn, "receipt", {
      ...heard(pace, turn.now),
      ...(isOpen ? {} : { hold: "repair" as const }),
    });
  fit(turn, "receipt");
}

/** @internal The heartbeat or the answer to a receipt names the sessions whose mailboxes are read now. */
export function hearRead(turn: Turn, sessions: Iterable<string>, words: number): void {
  const { come, gone, ...read } = nowRead(turn.state, { sessions, words });
  update(turn, read);
  leaveMailboxes(turn, gone);
  if (come.length > 0) holdOwnMail(turn);
}

function refusalDone(turn: Turn, attempt: Extract<Attempt, { kind: "refuse" }>): void {
  hearHere(turn, { kind: "refuse", store: storeOf(attempt.store) });
  drop(turn, attempt.call);
  outdate(turn, (one) => one.kind === "refuse" && one.messageId === attempt.messageId);
  update(turn, {
    refusals: refusalAnswered(turn.state.refusals, attempt.messageId, attempt.store),
    ...inEach(turn.state, (one) => complete(one, attempt.messageId, false)),
  });
  fit(turn, "refuse");
}
