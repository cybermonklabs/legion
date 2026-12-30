import type {
  SessionCallRefusal,
  SessionListResult,
  SessionMailPage,
  SessionPlaces,
} from "@legion/contracts/envoy-native";
import { isPassive, isRecoveryOpen, retryList, signIn } from "./follows";
import { takeAnswer } from "./list-answer";
import { pastGaps } from "./list-save";
import {
  acknowledge,
  complete,
  giveUpRead,
  isReadHeard,
  type Mailbox,
  outdateReads,
  pageShown,
  type ReadCall,
  takePage,
} from "./mailbox";
import type { Entry } from "./row";
import { countAtHost, ingest, movedStore, queueGaps, restore } from "./session-delivery";
import { paced, answer as refusalAnswered } from "./session-refusals";
import {
  type Attempt,
  lane,
  type Queued,
  remove,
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
  update(turn, {
    refusals: paced(turn.state.refusals, (old, id) => (id === attempt.messageId ? pace : old)),
  });
}

function settle(
  turn: Turn,
  kind: "list" | "mail" | "receipt",
  call: number,
  canClear = true
): void {
  if (kind === "mail") drop(turn, call);
  else remove(turn, kind, call);
  const pace = turn.state.lanes[kind];
  if (!canClear) return;
  if (!turn.state.attempts.some((attempt) => attempt.kind === kind && attempt.call > call))
    lane(turn, kind, opened(pace, turn.now));
  else if (!isClosed(pace, turn.now)) lane(turn, kind, answered(pace, turn.now));
}

/** @internal Only mail that a read brings ends a standstill of the reads, and no other answer. */
function settleRead(
  turn: Turn,
  { call, read }: Extract<Attempt, { kind: "mail" }>,
  bringsMail: boolean
): void {
  const { mail } = turn.state.lanes;
  settle(turn, "mail", call, !isPast(turn.state.mailbox, read));
  if (!bringsMail) lane(turn, "mail", unmoved(mail, turn.state.lanes.mail, turn.now));
}

function drop(turn: Turn, call: number): void {
  update(turn, { attempts: turn.state.attempts.filter((attempt) => attempt.call !== call) });
}

/** @internal A read that has ended while a newer one is out. Only the newer one's answer says how the lane goes on. */
function isPast({ reads, readsFrom }: Mailbox, { moment }: ReadCall): boolean {
  return moment < reads && moment <= readsFrom;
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

/** A try has ended without an answer. Where a newer one is out, its pause goes on, unless this pace waits longer. */
function defer(turn: Turn, attempt: Attempt, pace: Pace): void {
  drop(turn, attempt.call);
  if (attempt.kind === "mail")
    update(turn, { mailbox: giveUpRead(turn.state.mailbox, attempt.read) });
  const isRepeated = turn.state.attempts.some(
    (entry) =>
      entry.kind === attempt.kind &&
      entry.call > attempt.call &&
      (entry.kind !== "refuse" ||
        (attempt.kind === "refuse" && entry.messageId === attempt.messageId))
  );
  paceTo(turn, attempt, isRepeated ? longer(paceOf(turn, attempt), pace) : pace);
  if (attempt.kind === "list" && !isRepeated)
    update(turn, { follows: retryList(turn.state.follows) });
}

function fit(turn: Turn, verb: "list" | "mail" | "receipt" | "refuse"): void {
  if (!turn.state.unfit.has(verb)) return;
  const unfit = new Set(turn.state.unfit);
  unfit.delete(verb);
  update(turn, { unfit });
}

function refused(turn: Turn, attempt: Attempt, refusal: SessionCallRefusal): void {
  const isEnded = attempt.kind === "mail" && isPast(turn.state.mailbox, attempt.read);
  if (
    refusal.code === "other_mailbox" &&
    refusal.mailbox_id !== undefined &&
    attempt.kind !== "list" &&
    attempt.kind !== "end"
  ) {
    const before = turn.state.mailbox.store;
    if (attempt.kind === "mail") {
      settleRead(turn, attempt, false);
      update(turn, { mailbox: giveUpRead(turn.state.mailbox, attempt.read) });
    }
    restore(turn, refusal.mailbox_id);
    if (attempt.kind === "receipt") {
      const { store, otherStores } = turn.state.mailbox;
      const isSettled = before !== store || otherStores === undefined;
      settle(turn, "receipt", attempt.call, isSettled);
      const isOpen = turn.state.attempts.some(({ kind }) => kind === "receipt");
      if (!isSettled && !isOpen)
        lane(turn, "receipt", { ...turn.state.lanes.receipt, isElsewhere: true });
    }
    if (before === undefined) movedStore(turn);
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
      defer(turn, attempt, paceOf(turn, attempt));
      return;
    }
    update(turn, { follows });
    settle(turn, "list", Infinity);
    return;
  }
  const isWait = refusal.code === "unavailable" && refusal.retry_after_ms !== undefined;
  if (isEnded && !isWait) {
    defer(turn, attempt, paceOf(turn, attempt));
    return;
  }
  if (refusal.code === "no_list" && attempt.kind === "mail") {
    update(turn, { follows: signIn(turn.state.follows, "start") });
    defer(turn, attempt, paceOf(turn, attempt));
    return;
  }
  if (attempt.kind === "end" && refusal.code === "unavailable") {
    defer(turn, attempt, turn.state.lanes.end);
    return;
  }
  if (refusal.code === "unavailable" && refusal.retry_after_ms !== undefined) {
    defer(
      turn,
      attempt,
      named(paceOf(turn, attempt), refusal.retry_after_ms, turn.now, turn.random)
    );
    return;
  }
  const verb = attempt.kind === "end" ? "list" : attempt.kind;
  if (!turn.state.unfit.has(verb))
    turn.acts.push({ kind: "tell", notice: { kind: "call-unfit", call: verb } });
  update(turn, { unfit: new Set([...turn.state.unfit, verb]) });
  defer(turn, attempt, blocked(paceOf(turn, attempt), turn.now));
}

export function answer(turn: Turn, call: number, answer: SessionAnswer): void {
  const attempt = attemptOf(turn, call);
  if (attempt === undefined) return;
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

function listAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "list" }>,
  result: SessionListResult
): void {
  const { call } = attempt;
  if (!("status" in result) || !["stored", "changed", "no_list"].includes(result.status)) {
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
  settle(turn, "list", isNew ? Infinity : call, !(isLost && attempt.list.whole));
  if (!isNew) return;
  update(turn, {
    follows,
    saving: follows.news.some(({ id }) => id === saving?.id) ? saving : undefined,
  });
  if (isLost) owesRead(turn);
  fit(turn, "list");
  if (result.status === "stored") update(turn, { changedTries: 0 });
  if (result.status === "changed" && !isPassive(follows, turn.now)) {
    const changedTries = turn.state.changedTries + 1;
    update(turn, { changedTries });
    const { list } = turn.state.lanes;
    lane(turn, "list", overtaken(list, changedTries, call, turn.now, turn.random));
  }
  if (result.status === "stored" && attempt.list.signIn && !turn.state.ready) {
    update(turn, { ready: true });
    turn.acts.push({ kind: "ready" });
  }
}

function owesRead(turn: Turn): void {
  const { attempts, mailbox } = turn.state;
  update(turn, { mailbox: outdateReads(mailbox) });
  if (attempts.some((open) => open.kind === "mail" && open.read.moment === mailbox.reads)) return;
  const { mail } = turn.state.lanes;
  lane(turn, "mail", unmoved(mail, opened(mail, turn.now), turn.now));
}

function pageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  const { call, read } = attempt;
  const { lanes, mailbox, name } = turn.state;
  const old = mailbox.store;
  const isMoved = old !== undefined && old !== page.mailbox_id;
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
  const from = read.after.get(name);
  const isFurther = from !== undefined && (page.through.get(name)?.seq ?? 0n) > from;
  settleRead(turn, attempt, next.kind === "page" && (next.copies.length > 0 || isFurther));
  update(turn, {
    mailbox: next.state,
    attempts: turn.state.attempts.map((open) =>
      open.kind === "receipt"
        ? { ...open, request: pageShown(open.request, read, page, name) }
        : open
    ),
  });
  if (next.kind === "stale") return;
  update(turn, {
    gapDemand:
      next.gaps.length > 0 || call > (turn.state.gapDemand ?? Infinity)
        ? undefined
        : turn.state.gapDemand,
    hostPause: page.through.has(name) ? undefined : turn.state.hostPause,
  });
  if (old !== next.state.store) movedStore(turn);
  const { receipt } = turn.state.lanes;
  if (receipt.isElsewhere && next.state.otherStores === undefined)
    lane(turn, "receipt", opened(receipt, turn.now));
  countAtHost(turn, page.copies);
  if (page.through.has(name) && read.after.size === 0)
    update(turn, { handledAnswered: page.host_handled ?? null });
  const { row } = turn.state;
  const entries = row.entries.filter((entry) => !isForgotten(entry, page, read, name));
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
  queueGaps(
    turn,
    next.gaps.map((gap) => ({
      store: page.mailbox_id,
      gap,
      ...(isRecoveryOpen(turn.state.follows) && gap.kind === "lost" && gap.session === name
        ? { followsSlept: true as const }
        : {}),
    }))
  );
  ingest(turn, next.copies, page.mailbox_id);
  update(turn, {
    counters: { ...turn.state.counters, page: turn.state.counters.page + next.copies.length },
  });
}

function isForgotten(
  { item, place }: Entry<Queued>,
  page: SessionMailPage,
  read: ReadCall,
  session: string
): boolean {
  if (place.kind !== "gone" || !("mail" in item)) return false;
  if (page.copies.some(({ message_id }) => message_id === item.mail.message_id)) return false;
  if (item.store !== page.mailbox_id) return true;
  if (item.mail.seq <= (read.after.get(session) ?? 0n)) return false;
  const through = page.through.get(session)?.seq;
  const isPartial = page.more || page.retry_after_ms !== undefined;
  return !isPartial || (through !== undefined && item.mail.seq <= through);
}

function receiptAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "receipt" }>,
  result: SessionPlaces
): void {
  const { call } = attempt;
  if (result.mailbox_id !== attempt.request.mailbox_id) {
    restore(turn, result.mailbox_id);
    settle(turn, "receipt", call);
    return;
  }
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
  if (isLower && !isClosed(pace, turn.now))
    lane(turn, "receipt", { ...heard(pace, turn.now), ...(isOpen ? {} : { isRepair: true }) });
  fit(turn, "receipt");
}

function refusalDone(turn: Turn, attempt: Extract<Attempt, { kind: "refuse" }>): void {
  if (turn.state.refusals.pending.get(attempt.messageId)?.store !== attempt.store) return;
  update(turn, {
    refusals: refusalAnswered(turn.state.refusals, attempt.messageId, attempt.store),
    mailbox: complete(turn.state.mailbox, attempt.messageId, false),
    attempts: turn.state.attempts.filter(
      (entry) => entry.kind !== "refuse" || entry.messageId !== attempt.messageId
    ),
  });
  fit(turn, "refuse");
}
