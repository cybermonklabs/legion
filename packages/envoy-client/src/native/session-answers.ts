import type {
  SessionCallRefusal,
  SessionListResult,
  SessionMailPage,
  SessionPlaces,
} from "@legion/contracts/envoy-native";
import { isRecoveryOpen, retryList, signIn } from "./follows";
import { takeAnswer } from "./list-answer";
import { pastGaps } from "./list-save";
import { acknowledge, complete, confirmIn, outdateReads, type ReadCall, takePage } from "./mailbox";
import type { Entry } from "./row";
import { ingest, movedStore, queueGaps, restore } from "./session-delivery";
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
  type Pace,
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
  remove(turn, kind, call);
  const pace = turn.state.lanes[kind];
  if (!canClear) return;
  if (!turn.state.attempts.some((attempt) => attempt.kind === kind))
    lane(turn, kind, opened(pace, turn.now));
  else if (!isClosed(pace, turn.now)) lane(turn, kind, answered(pace, turn.now));
}

export function malformed(turn: Turn, call: number): void {
  const attempt = turn.state.attempts.find((entry) => entry.call === call);
  if (attempt !== undefined) defer(turn, attempt, paceOf(turn, attempt));
}

/** A try has ended without an answer. Where a newer one is out, its pause goes on, unless this pace waits longer. */
function defer(turn: Turn, attempt: Attempt, pace: Pace): void {
  update(turn, { attempts: turn.state.attempts.filter(({ call }) => call !== attempt.call) });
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
  if (
    refusal.code === "other_mailbox" &&
    refusal.mailbox_id !== undefined &&
    attempt.kind !== "list" &&
    attempt.kind !== "end"
  ) {
    const before = turn.state.mailbox.store;
    restore(turn, refusal.mailbox_id);
    if (before === undefined) movedStore(turn);
    if (attempt.kind === "mail" || attempt.kind === "receipt")
      settle(turn, attempt.kind, attempt.call);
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
  const attempt = turn.state.attempts.find((entry) => entry.call === call);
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
  if (result.status === "stored" && attempt.list.signIn && !turn.state.ready) {
    update(turn, { ready: true });
    turn.acts.push({ kind: "ready" });
  }
}

/** A recovery begins: its read goes as soon as its sign-in is stored, and pauses begin anew after that. */
function owesRead(turn: Turn): void {
  update(turn, { mailbox: outdateReads(turn.state.mailbox) });
  const { attempts, lanes } = turn.state;
  if (!attempts.some(({ kind }) => kind === "mail"))
    lane(turn, "mail", opened(lanes.mail, turn.now));
}

function pageAnswered(
  turn: Turn,
  attempt: Extract<Attempt, { kind: "mail" }>,
  page: SessionMailPage
): void {
  const { call } = attempt;
  const old = turn.state.mailbox.store;
  const isMoved = old !== undefined && old !== page.mailbox_id;
  const keep = new Set([
    ...turn.state.row.entries
      .filter(({ place }) => (isMoved ? place.kind === "open" : place.kind !== "gone"))
      .flatMap(({ item }) => ("mail" in item ? [item.mail.message_id] : [])),
    ...(isMoved ? [] : turn.state.refusals.pending.keys()),
  ]);
  const isReadOpen = turn.state.attempts.some((open) => open.kind === "mail" && open.call !== call);
  const next = takePage(
    turn.state.mailbox,
    attempt.read,
    page,
    keep,
    turn.now,
    turn.random,
    isReadOpen
  );
  if (next.kind === "unreadable") {
    malformed(turn, call);
    return;
  }
  settle(turn, "mail", call);
  update(turn, { mailbox: next.state });
  if (next.kind === "stale") return;
  update(turn, {
    gapDemand:
      next.gaps.length > 0 || call > (turn.state.gapDemand ?? Infinity)
        ? undefined
        : turn.state.gapDemand,
    hostPause: undefined,
  });
  if (old !== next.state.store) movedStore(turn);
  if (attempt.read.after.size === 0) update(turn, { handledAnswered: page.host_handled ?? null });
  const { row, name } = turn.state;
  const entries = row.entries.filter((entry) => !isForgotten(entry, page, attempt.read, name));
  update(turn, { row: { ...row, entries } });
  fit(turn, "mail");
  if (!turn.state.lastHandledTold) {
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
  const readOpen = turn.state.attempts.some(({ kind }) => kind === "mail");
  update(turn, {
    mailbox: acknowledge(
      turn.state.mailbox,
      spot,
      attempt.request.gaps,
      readOpen,
      attempt.request.mailbox_id
    ),
    handledAnswered: attempt.request.handled ?? turn.state.handledAnswered,
    attempts: turn.state.attempts.map((open) =>
      open.kind === "mail" ? { ...open, read: confirmIn(open.read, attempt.request.gaps) } : open
    ),
    receipts: turn.state.receipts + 1,
    movedAt: spot.seq > (turn.state.mailbox.answered?.seq ?? 0n) ? turn.now : turn.state.movedAt,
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
