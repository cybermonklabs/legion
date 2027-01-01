import type {
  SessionCallRefusal,
  SessionListResult,
  SessionMailCopy,
  SessionMailPage,
  SessionPlaces,
} from "@legion/contracts/envoy-native";
import {
  type Follows,
  isListHeldBack,
  isListWanted,
  isPassive,
  isRecoveryOpen,
  type ListCall,
  signInForRead,
  withoutTry,
} from "./follows";
import { takeAnswer, withNamed } from "./list-answer";
import { isQuestion, NO_LIST_ROW, rowAnswered, rowTooLarge, withOwnStart } from "./list-row";
import { pastGaps } from "./list-save";
import {
  acknowledge,
  complete,
  giveUpRead,
  hasMoreToRead,
  isBelowRead,
  isReadHeard,
  leavePassedNumbers,
  type Mailbox,
  outdateReads,
  pageShown,
  type ReadCall,
  takePage,
} from "./mailbox";
import type { Entry } from "./row";
import { countAtHost, ingestPage, movedStore, queueGaps, restore } from "./session-delivery";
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
  type SessionRequest,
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
  const { wait } = pace;
  const newer = turn.state.attempts.filter((one) => one.kind === kind && one.call > call);
  const isPauseOver = wait?.call !== undefined && !newer.some((one) => one.call === wait.call);
  const isOfNewer = kind !== "mail" && isPauseOver && wait.call > call;
  if (!isOfNewer && (newer.length === 0 || isPauseOver)) lane(turn, kind, opened(pace, turn.now));
  else lane(turn, kind, answered(pace, turn.now));
}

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

function tellUnfit(turn: Turn, call: SessionRequest["verb"]): void {
  if (!turn.state.unfit.has(call))
    turn.acts.push({ kind: "tell", notice: { kind: "call-unfit", call } });
  update(turn, { unfit: new Set([...turn.state.unfit, call]) });
}

function fit(turn: Turn, verb: "list" | "mail" | "receipt" | "refuse"): void {
  const unfit = new Set(turn.state.unfit);
  unfit.delete(verb);
  update(turn, { unfit });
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
      mailbox: outdateReads(mailbox),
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

function endAnswered(turn: Turn): void {
  const { end } = turn.state;
  if (end !== undefined) update(turn, { end: { ...end, answered: true } });
  remove(turn, "end");
  lane(turn, "end", {});
}

function hearPast(turn: Turn, call: number, answer: SessionAnswer): void {
  const past = turn.state.past.get(call);
  if (past === undefined || turn.now >= past.until) return;
  const { attempt } = past;
  const ms = "refusal" in answer ? answer.refusal.retry_after_ms : undefined;
  if ((attempt.kind === "refuse" || attempt.kind === "receipt") && ms !== undefined)
    defer(turn, attempt, named(paceOf(turn, attempt), ms, turn.now, turn.random));
  if (attempt.kind === "list" && "result" in answer)
    update(turn, {
      follows: withNamed(turn.state.follows, attempt.list, answer.result as SessionListResult),
    });
  const naming = namingOf(attempt);
  const { mailbox_id = undefined } =
    "refusal" in answer ? answer.refusal : "mailbox_id" in answer.result ? answer.result : {};
  if (mailbox_id === undefined || mailbox_id === naming?.store) return;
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
  update(turn, { mailbox: outdateReads(mailbox) });
  if (attempts.some((open) => open.kind === "mail" && open.read.moment === mailbox.reads)) return;
  lane(turn, "mail", readAtOnce(lanes.mail, turn.now) ?? lanes.mail);
}

const MOST_STORES = 16;

function pageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  const { call, read } = attempt;
  const { follows, lanes, mailbox, name } = turn.state;
  const old = mailbox.store;
  const isMoved = old !== page.mailbox_id;
  const keep = new Set([
    ...turn.state.row.entries
      .filter(({ place }) => (isMoved ? place.kind === "open" : place.kind !== "gone"))
      .flatMap(({ item }) => ("mail" in item ? [item.mail.message_id] : [])),
    ...(isMoved ? [] : turn.state.refusals.pending.keys()),
    ...turn.state.row.entries.flatMap(({ item }) => ("gap" in item ? [item.gap.gap_id] : [])),
    ...follows.news.flatMap(({ news }) => (news.gap === undefined ? [] : [news.gap.gap_id])),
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
  const isWaitNamed = page.retry_after_ms !== undefined;
  const isBack = !isMoved && mailbox.answered !== undefined && next.state.answered === undefined;
  const reachedBefore = isBack ? undefined : turn.state.furthest.get(page.mailbox_id);
  const furthest = reachedBefore ?? new Map<string, bigint>();
  const further = [...page.through].flatMap(([of, { seq }]) =>
    seq > (furthest.get(of) ?? 0n) ? [[of, seq] as const] : []
  );
  const isFurther = further.some(([of, seq]) => seq > (read.after.get(of) ?? seq));
  const isProgress =
    isFurther || next.copies.some(isUnasked) || (isWaitNamed && !hasMoreToRead(next.state));
  settleRead(turn, attempt, next.kind === "page" && isProgress);
  update(turn, {
    mailbox: leavePassedNumbers(next.state, (id) => turn.state.refusals.pending.has(id)),
    attempts: turn.state.attempts.map((open) =>
      open.kind === "receipt"
        ? { ...open, request: pageShown(turn.state.mailbox, open.request, read, page) }
        : open
    ),
  });
  if (next.kind === "stale") return;
  const others = [...turn.state.furthest].filter(([store]) => store !== page.mailbox_id);
  const reached = [page.mailbox_id, new Map([...furthest, ...further])] as const;
  update(turn, {
    furthest: new Map([...others.slice(1 - MOST_STORES), reached]),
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
  ingestPage(turn, page, next.copies);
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
