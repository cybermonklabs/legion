import type {
  SessionCallRefusal,
  SessionListResult,
  SessionMailCopy,
  SessionMailPage,
  SessionPlaces,
} from "@legion/contracts/envoy-native";
import { isPassive, isRecoveryOpen, type ListCall, signInForRead } from "./follows";
import { takeAnswer, withNamed } from "./list-answer";
import { pastGaps } from "./list-save";
import {
  acknowledge,
  complete,
  giveUpRead,
  isBelowRead,
  isReadHeard,
  type Mailbox,
  outdateReads,
  pageShown,
  type ReadCall,
  takePage,
} from "./mailbox";
import type { Entry } from "./row";
import { countAtHost, ingest, movedStore, queueGaps, restore } from "./session-delivery";
import { answeredHere, heardElsewhere, type Naming } from "./session-elsewhere";
import { close, paced, answer as refusalAnswered } from "./session-refusals";
import {
  type Attempt,
  drop,
  lane,
  namingOf,
  outdate,
  type Queued,
  remove,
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
  longer,
  named,
  opened,
  overtaken,
  type Pace,
  readAtOnce,
  refusedAgain,
  unmoved,
} from "./session-waits";

function paceOf(turn: Turn, attempt: Attempt): Pace {
  return attempt.kind === "refuse"
    ? (turn.state.refusals.pending.get(attempt.messageId) ?? {})
    : turn.state.lanes[attempt.kind];
}

function paceTo(turn: Turn, attempt: Attempt, pace: Pace): void {
  if (attempt.kind !== "refuse") {
    lane(turn, attempt.kind, pace);
    return;
  }
  const { messageId } = attempt;
  const { refusals } = turn.state;
  if (refusals.pending.has(messageId))
    update(turn, { refusals: paced(refusals, (old, id) => (id === messageId ? pace : old)) });
  else if (pace.closedUntil !== undefined)
    update(turn, { refusals: close(refusals, messageId, pace.closedUntil) });
}

function settle(
  turn: Turn,
  kind: "list" | "mail" | "receipt",
  call: number,
  canClear = true
): void {
  if (kind === "list") remove(turn, kind, call);
  else drop(turn, call);
  if (kind === "receipt")
    outdate(turn, (attempt) => attempt.kind === "receipt" && attempt.call < call);
  const pace = turn.state.lanes[kind];
  if (!canClear) return;
  if (!turn.state.attempts.some((attempt) => attempt.kind === kind && attempt.call > call))
    lane(turn, kind, opened(pace, turn.now));
  else lane(turn, kind, answered(pace, turn.now));
}

/** @internal Of the answers to a read only a page that goes further ends a standstill, or one with mail that the host has not been asked about. */
function settleRead(
  turn: Turn,
  { call, read }: Extract<Attempt, { kind: "mail" }>,
  isProgress: boolean
): void {
  const { lanes, mailbox } = turn.state;
  const isNewestSettled = mailbox.pagedFrom === mailbox.reads;
  settle(turn, "mail", call, !isPast(mailbox, read) || isNewestSettled);
  if (!isProgress) lane(turn, "mail", unmoved(lanes.mail, turn.state.lanes.mail, turn.now));
}

/** @internal A read that has ended, and a newer one has gone out since. Until a page settles that one, only its own answer says how the lane goes on. */
function isPast(
  { reads, readsFrom }: Mailbox,
  { moment }: ReadCall,
  endedFrom = readsFrom
): boolean {
  return moment < reads && moment <= endedFrom;
}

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

function defer(turn: Turn, attempt: Attempt, pace: Pace): void {
  drop(turn, attempt.call);
  if (attempt.kind === "mail")
    update(turn, { mailbox: giveUpRead(turn.state.mailbox, attempt.read) });
  paceTo(turn, attempt, attempt.isRepeated ? longer(paceOf(turn, attempt), pace) : pace);
}

function hearElsewhere(turn: Turn, call: number, naming: Naming | undefined, other: string): void {
  const { calls, elsewhere } = turn.state;
  if (naming === undefined || naming.store === other) return;
  update(turn, {
    elsewhere: heardElsewhere(elsewhere, naming, call, calls, turn.now, turn.random),
  });
}

function hearHere(turn: Turn, naming: Naming): void {
  update(turn, { elsewhere: answeredHere(turn.state.elsewhere, naming) });
}

function fit(turn: Turn, verb: "list" | "mail" | "receipt" | "refuse"): void {
  const unfit = new Set(turn.state.unfit);
  unfit.delete(verb);
  update(turn, { unfit });
}

/** Whether a sign-in that is owed now takes the place of this list. */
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
    update(turn, { follows });
    settle(turn, "list", Infinity);
    return;
  }
  const { lanes, mailbox } = turn.state;
  const endedFrom = refusal.code === "no_list" ? mailbox.endedFrom : mailbox.readsFrom;
  const isEnded = attempt.kind === "mail" && isPast(mailbox, attempt.read, endedFrom);
  const isWait = refusal.retry_after_ms !== undefined;
  if (!isWait && (isEnded || isAbandoned(turn.state, attempt))) {
    defer(turn, attempt, paceOf(turn, attempt));
    return;
  }
  const next =
    attempt.kind === "mail" && attempt.read.moment <= mailbox.endedFrom
      ? readAtOnce(lanes.mail, turn.now)
      : undefined;
  if (refusal.code === "no_list" && attempt.kind === "mail") {
    update(turn, {
      follows: signInForRead(turn.state.follows),
      mailbox: outdateReads(mailbox),
    });
    defer(turn, attempt, next ?? refusedAgain(lanes.mail, attempt.call, turn.now, turn.random));
    return;
  }
  if (attempt.kind === "end" && isWait) {
    defer(turn, attempt, turn.state.lanes.end);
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
  if (next !== undefined) {
    defer(turn, attempt, next);
    return;
  }
  const verb = attempt.kind === "end" ? "list" : attempt.kind;
  if (!turn.state.unfit.has(verb))
    turn.acts.push({ kind: "tell", notice: { kind: "call-unfit", call: verb } });
  update(turn, { unfit: new Set([...turn.state.unfit, verb]) });
  defer(turn, attempt, blocked(paceOf(turn, attempt)));
}

function hearPast(turn: Turn, call: number, answer: SessionAnswer): void {
  const past = turn.state.past.get(call);
  if (past === undefined || turn.now >= past.until) return;
  const { attempt } = past;
  const ms = "refusal" in answer ? answer.refusal.retry_after_ms : undefined;
  if (attempt.kind === "refuse" && ms !== undefined)
    defer(turn, attempt, named(paceOf(turn, attempt), ms, turn.now, turn.random));
  if (attempt.kind === "list" && "result" in answer)
    update(turn, {
      follows: withNamed(turn.state.follows, attempt.list, answer.result as SessionListResult),
    });
  const naming = namingOf(attempt);
  const { mailbox_id = undefined } =
    "refusal" in answer ? answer.refusal : "mailbox_id" in answer.result ? answer.result : {};
  if (mailbox_id === undefined || ("refusal" in answer && mailbox_id === naming?.store)) return;
  hearElsewhere(turn, call, naming, mailbox_id);
  restore(turn, mailbox_id, attempt.pages);
}

export function answer(turn: Turn, call: number, answer: SessionAnswer): void {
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
      if (
        "status" in answer.result &&
        answer.result.status === "ended" &&
        turn.state.end !== undefined
      ) {
        update(turn, { end: { ...turn.state.end, answered: true } });
        remove(turn, "end");
        lane(turn, "end", {});
      } else malformed(turn, call);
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

/** Whether a list only asked about another one that a heartbeat had named: whatever it hears, it does not go again. */
const isQuestion = ({ changes, debts, notices }: ListCall): boolean =>
  debts.start === undefined &&
  debts.rights === undefined &&
  changes.length === 0 &&
  notices.size === 0;

/** The newest try of the same list: a definite answer to any of them ends the others, also once another list has to take its place. */
function lastTry({ state }: Turn, { call, list }: Extract<Attempt, { kind: "list" }>): number {
  const tries = state.attempts.flatMap((one) =>
    one.kind === "list" && one.list.version === list.version ? [one.call] : []
  );
  return Math.max(call, ...tries);
}

/** Whether this try signs in for another reason than that list, so its answer can still name the list that stands. */
const isOtherStart = (attempt: Attempt, { debts }: ListCall): boolean =>
  attempt.kind === "list" && attempt.list.start && attempt.list.debts.start !== debts.start;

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
  countNotices(turn, list, result);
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

/** A list that names no newer notice than the last one is another part of it, or its repeat. A notice that still stands after `stored`
 * goes in the next list too, so that one waits as for a newer notice. */
function countNotices(turn: Turn, { notices }: ListCall, result: SessionListResult): void {
  const { tries, newest: before } = turn.state.confirming;
  const { saved } = turn.state.follows;
  const isAgain = (topic: string, notice: number) =>
    result.status === "stored" && saved.get(topic) === notice;
  const settled = [...notices].filter(([topic, notice]) => !isAgain(topic, notice));
  const newest = Math.max(before, ...settled.map(([, notice]) => notice));
  if (result.status === "stored" && result.list.taken_off.size + result.added.length === 0)
    update(turn, { confirming: { tries: 0, newest } });
  else if (newest > before || settled.length < notices.size)
    update(turn, {
      confirming: {
        tries: tries + 1,
        newest,
        pace: overtaken({}, tries + 2, turn.now, turn.random),
      },
    });
}

function owesRead(turn: Turn): void {
  const { attempts, lanes, mailbox } = turn.state;
  update(turn, { mailbox: outdateReads(mailbox) });
  if (attempts.some((open) => open.kind === "mail" && open.read.moment === mailbox.reads)) return;
  lane(turn, "mail", readAtOnce(lanes.mail, turn.now) ?? lanes.mail);
}

function pageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  const { call, read } = attempt;
  const { lanes, mailbox, name } = turn.state;
  const old = mailbox.store;
  const isMoved = old !== page.mailbox_id;
  const keep = new Set([
    ...turn.state.row.entries
      .filter(({ place }) => (isMoved ? place.kind === "open" : place.kind !== "gone"))
      .flatMap(({ item }) => ("mail" in item ? [item.mail.message_id] : [])),
    ...(isMoved ? [] : turn.state.refusals.pending.keys()),
  ]);
  const next = takePage(mailbox, read, page, keep, turn.now, turn.random);
  if (next.kind === "unreadable") {
    defer(turn, attempt, lanes.mail);
    return;
  }
  for (const { message_id: messageId } of page.copies.filter((copy) => isBelowRead(read, copy)))
    turn.acts.push({ kind: "line", what: "copy-below-read", messageId, since: turn.now });
  if (read.mailbox_id === page.mailbox_id) hearHere(turn, { kind: "mail", store: page.mailbox_id });
  const { putAside, row: before } = turn.state;
  const isUnasked = ({ message_id: id }: SessionMailCopy): boolean =>
    !putAside.has(id) &&
    !before.entries.some(({ key, since }) => key === id && since !== undefined);
  const isFurther = [...read.after].some(([of, from]) => (page.through.get(of)?.seq ?? 0n) > from);
  settleRead(turn, attempt, next.kind === "page" && (isFurther || next.copies.some(isUnasked)));
  update(turn, {
    mailbox: next.state,
    attempts: turn.state.attempts.map((open) =>
      open.kind === "receipt"
        ? { ...open, request: pageShown(turn.state.mailbox, open.request, read, page) }
        : open
    ),
  });
  if (next.kind === "stale") return;
  update(turn, {
    gapDemand:
      next.gaps.length > 0 || call > (turn.state.gapDemand ?? Infinity)
        ? undefined
        : turn.state.gapDemand,
    hostPause: undefined,
  });
  if (old !== next.state.store) movedStore(turn);
  countAtHost(turn, page.copies);
  if (page.through.has(name) && read.after.size === 0)
    update(turn, { handledAnswered: page.host_handled ?? null });
  const { row } = turn.state;
  const entries = row.entries.filter((entry) => !isForgotten(entry, page, name));
  update(turn, { row: { ...row, entries } });
  fit(turn, "mail");
  if (page.through.has(name) && !turn.state.lastHandledTold) {
    update(turn, { lastHandledTold: true });
    if (page.host_handled !== undefined)
      turn.acts.push({
        kind: "tell",
        notice: { kind: "last-handled", messageId: page.host_handled.message_id },
      });
  }
  if (next.isPastGaps) update(turn, { follows: pastGaps(turn.state.follows) });
  ingest(turn, next.copies, page.mailbox_id);
  queueGaps(
    turn,
    next.gaps.map((gap) => ({
      gap,
      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name
        ? { followsSlept: true as const }
        : {}),
    }))
  );
  update(turn, {
    counters: { ...turn.state.counters, page: turn.state.counters.page + next.copies.length },
  });
}

function isForgotten(
  { item, place }: Entry<Queued>,
  page: SessionMailPage,
  session: string
): boolean {
  if (place.kind !== "gone" || !("mail" in item)) return false;
  if (page.copies.some(({ message_id }) => message_id === item.mail.message_id)) return false;
  if (item.store !== page.mailbox_id) return true;
  const through = page.through.get(session)?.seq;
  return through !== undefined && item.mail.seq <= through;
}

function receiptAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "receipt" }>,
  result: SessionPlaces
): void {
  const { call } = attempt;
  if (result.mailbox_id !== attempt.request.mailbox_id) {
    hearElsewhere(turn, call, namingOf(attempt), result.mailbox_id);
    restore(turn, result.mailbox_id, attempt.pages);
    settle(turn, "receipt", call);
    return;
  }
  hearHere(turn, { kind: "receipt", store: result.mailbox_id });
  const spot = result.places.get(turn.state.name) ??
    turn.state.mailbox.answered ?? { seq: 0n, log_seq: 0n, log_id: result.log_id };
  const mailbox = acknowledge(turn.state.mailbox, attempt.request, spot, turn.now);
  const isHigher = (mailbox.answered?.seq ?? 0n) > (turn.state.mailbox.answered?.seq ?? 0n);
  update(turn, {
    mailbox,
    handledAnswered: attempt.request.handled ?? turn.state.handledAnswered,
    receipts: turn.state.receipts + 1,
    movedAt: isHigher ? turn.now : turn.state.movedAt,
  });
  const isLower = spot.seq < (turn.state.mailbox.sentPlace ?? 0n);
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

function refusalDone(turn: Turn, attempt: Extract<Attempt, { kind: "refuse" }>): void {
  hearHere(turn, { kind: "refuse", store: attempt.store });
  drop(turn, attempt.call);
  outdate(turn, (one) => one.kind === "refuse" && one.messageId === attempt.messageId);
  update(turn, {
    refusals: refusalAnswered(turn.state.refusals, attempt.messageId, attempt.store),
    mailbox: complete(turn.state.mailbox, attempt.messageId, false),
  });
  fit(turn, "refuse");
}
