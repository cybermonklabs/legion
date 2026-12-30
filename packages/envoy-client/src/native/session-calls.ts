import {
  endSent,
  isListWanted,
  isMailHeld,
  isPassive,
  passiveListAt,
  retryList,
  startList,
} from "./follows";
import {
  handled,
  isPlaceNew,
  isReadHeard,
  isSafe,
  place,
  readSent,
  readWanted,
  reread,
  sendPlace,
  standingPlace,
} from "./mailbox";
import { forget, hostIsDone } from "./row";
import { free, hasWaiting } from "./session-delivery";
import { paced } from "./session-refusals";
import { askSignIn, needsSignIn } from "./session-rights";
import {
  lane,
  later,
  newestHandled,
  type Session,
  send,
  type Turn,
  update,
  waiting,
} from "./session-state";
import { canGo, idle, type Pace, sent } from "./session-waits";

const END_AGAIN_MS = 250;

function can(turn: Turn, pace: Pace): boolean {
  if (canGo(pace, turn.now)) return true;
  if (pace.blockedAt === undefined) later(turn, pace.wait?.until);
  return false;
}

export function callList(turn: Turn): void {
  const end = turn.state.end;
  if (
    end !== undefined &&
    (end.forever ||
      end.sent ||
      turn.now >= end.sendAt ||
      !isMailHeld(turn.state.follows) ||
      !owed(turn.state))
  )
    return;
  if (!can(turn, turn.state.lanes.list)) return;
  const follows =
    turn.state.follows.open === undefined ? turn.state.follows : retryList(turn.state.follows);
  const next = startList(follows, turn.now);
  if (next === undefined) {
    for (const word of follows.changes.values()) later(turn, word.until);
    later(turn, passiveListAt(follows, turn.now));
    return;
  }
  if (needsSignIn(follows.under, isPassive(follows, turn.now))) {
    if (follows.under.signingIn === undefined) {
      update(turn, { follows: { ...follows, under: askSignIn(follows.under, turn.now) } });
      turn.acts.push({ kind: "sign-in-again" });
    }
    return;
  }
  const { call, version, sentAt, over, savedNews, signIn, debts, changes, notices, ...request } =
    next.call;
  update(turn, { follows: next.state });
  const number = send(turn, { verb: "list", request }, { kind: "list", list: next.call });
  waiting(turn, "list", number);
}

export function callRead(turn: Turn): void {
  if (isMailHeld(turn.state.follows)) return;
  if (
    turn.state.end !== undefined &&
    (turn.now >= turn.state.end.sendAt ||
      turn.state.mailbox.reading !== "none" ||
      !owed(turn.state))
  )
    return;
  if (!can(turn, turn.state.lanes.mail)) return;
  const demand = readWanted(turn.state.mailbox, {
    now: turn.now,
    isFree: free(turn.state),
    hasWaiting: hasWaiting(turn.state),
    listDue: isMailHeld(turn.state.follows),
    until: turn.state.mailbox.otherStores === undefined ? turn.state.hostPause : undefined,
    gaps: turn.state.gapDemand !== undefined,
  });
  if (demand === undefined) {
    later(turn, turn.state.hostPause);
    later(turn, turn.state.mailbox.wait?.until);
    return;
  }
  const { moment, isFirst, ...request } = demand;
  update(turn, { mailbox: readSent(turn.state.mailbox, demand, turn.now) });
  const call = send(turn, { verb: "mail", request }, { kind: "mail", read: demand });
  waiting(turn, "mail", call);
  const reason =
    turn.state.mailbox.reading !== "stands"
      ? "from-place"
      : turn.state.gapDemand !== undefined
        ? "gaps"
        : turn.state.mailbox.isReadOwed
          ? "recovery"
          : turn.state.mailbox.hasMore
            ? "page"
            : "reach";
  update(turn, {
    counters: {
      ...turn.state.counters,
      reads: {
        ...turn.state.counters.reads,
        [reason]: (turn.state.counters.reads[reason] ?? 0) + 1,
      },
    },
  });
}

function receiptOf(state: Session) {
  const spot = place(state.mailbox);
  const host = handled(state.mailbox, state.follows.base?.log_id);
  const newest =
    host === null
      ? null
      : newestHandled(state.handledAnswered, host, state.follows.base?.log_id ?? "");
  const fresh = newest !== state.handledAnswered ? newest : null;
  if (spot === undefined && fresh === null && state.mailbox.savedGaps.length === 0)
    return undefined;
  return { spot: standingPlace(state.mailbox), handled: fresh, gaps: state.mailbox.savedGaps };
}

function hasReceipt(state: Session): boolean {
  return state.mailbox.reading === "none"
    ? [...state.mailbox.identities.values()].some(
        ({ completed, numbers }) => completed !== undefined && numbers.size > 0
      ) || state.mailbox.savedGaps.length > 0
    : receiptOf(state) !== undefined;
}

function owed(state: Session): boolean {
  return (
    state.refusals.pending.size > 0 ||
    state.attempts.some(({ kind }) => kind === "receipt") ||
    hasReceipt(state)
  );
}

export function restLanes(turn: Turn): void {
  const { follows, mailbox, gapDemand, lanes } = turn.state;
  const wants = {
    list: isListWanted(follows),
    mail:
      isMailHeld(follows) ||
      readWanted(mailbox, { now: Infinity, isFree: true, gaps: gapDemand !== undefined }) !==
        undefined,
    receipt: hasReceipt(turn.state),
  };
  for (const kind of ["list", "mail", "receipt"] as const) {
    if (wants[kind]) continue;
    const pace = idle(lanes[kind], turn.now);
    if (pace !== lanes[kind]) lane(turn, kind, pace);
    later(turn, pace.wait?.until);
  }
  const isHeldBack =
    follows.hostQuestion !== undefined || follows.news.some(({ holds }) => holds === "list");
  if (!wants.list && !isHeldBack) update(turn, { changedTries: 0 });
  update(turn, {
    attempts: turn.state.attempts.filter(
      (attempt) => attempt.kind !== "mail" || isReadHeard(mailbox, attempt.read, turn.now)
    ),
  });
}

export function callReceipt(turn: Turn): void {
  if (
    turn.state.mailbox.reading === "none" ||
    turn.state.mailbox.store === undefined ||
    turn.state.end?.sent
  )
    return;
  const receipt = receiptOf(turn.state);
  if (receipt === undefined) return;
  if (turn.state.lanes.receipt.isRepair && isPlaceNew(turn.state.mailbox))
    lane(turn, "receipt", {});
  const isNews = receipt.handled !== null || receipt.gaps.length > 0;
  if (!(turn.state.lanes.receipt.isRepair && isNews) && !can(turn, turn.state.lanes.receipt))
    return;
  const row = turn.state.row.entries.flatMap(({ item }) =>
    "mail" in item ? [{ store: item.store, spot: item.mail }] : []
  );
  if (!isSafe(turn.state.mailbox, row, turn.state.refusals.pending, receipt.spot)) {
    const pace = sent(turn.state.lanes.receipt, 0, turn.now, turn.random);
    lane(turn, "receipt", pace);
    update(turn, {
      mailbox: reread(turn.state.mailbox),
      row: forget(turn.state.row, (item) => "mail" in item),
      hostPause: pace.wait?.until,
    });
    turn.acts.push({ kind: "line", what: "unsafe-receipt", since: turn.now });
    later(turn, pace.wait?.until);
    return;
  }
  const request = {
    mailbox_id: turn.state.mailbox.store,
    log_id: turn.state.follows.base?.log_id ?? turn.state.mailbox.number.log_id,
    places: new Map(receipt.spot === undefined ? [] : [[turn.state.name, receipt.spot]]),
    handled: receipt.handled,
    gaps: receipt.gaps,
    given_again: [],
  };
  update(turn, { mailbox: sendPlace(turn.state.mailbox, receipt.spot) });
  const call = send(turn, { verb: "receipt", request }, { kind: "receipt", request });
  waiting(turn, "receipt", call);
}

export function callRefusals(turn: Turn): void {
  if (turn.state.mailbox.reading === "none" || turn.state.end?.sent) return;
  const refusals = paced(turn.state.refusals, (value, messageId) => {
    if (!can(turn, value)) return value;
    const call = send(
      turn,
      {
        verb: "refuse",
        request: {
          mailbox_id: value.store,
          session: turn.state.name,
          seq: value.spot.seq,
          reason: value.reason,
        },
      },
      { kind: "refuse", messageId, store: value.store }
    );
    const pace = sent(value, call, turn.now, turn.random);
    later(turn, pace.wait?.until);
    return pace;
  });
  update(turn, { refusals });
}

export function callEnds(turn: Turn): void {
  let end = turn.state.end;
  if (end === undefined || turn.now >= end.last) return;
  if (!end.sent) {
    if (turn.state.up && turn.now >= end.sendAt) {
      callRefusals(turn);
      callReceipt(turn);
    }
    const isSigningIn =
      end.forever &&
      turn.state.attempts.some((attempt) => attempt.kind === "list" && attempt.list.start);
    const canSend =
      turn.state.mailbox.reading !== "none" || !end.forever || !isMailHeld(turn.state.follows);
    if (
      turn.now < end.sendAt &&
      (isSigningIn || !hostIsDone(turn.state.row) || (canSend && owed(turn.state)))
    ) {
      later(turn, end.sendAt);
      return;
    }
    const listId = turn.state.follows.newestList;
    end = { ...end, sent: true, listId, answered: !end.forever || listId === undefined };
    update(turn, {
      end,
      follows: endSent(turn.state.follows),
      attempts: turn.state.attempts.filter(({ kind }) => kind === "end"),
    });
    turn.acts.push({ kind: "end-presence" });
  }
  if (
    !end.forever ||
    end.answered ||
    end.listId === undefined ||
    !turn.state.up ||
    !can(turn, turn.state.lanes.end)
  )
    return;
  const call = send(
    turn,
    { verb: "list", request: { end: true, list_id: end.listId } },
    { kind: "end", listId: end.listId }
  );
  waiting(turn, "end", call, END_AGAIN_MS);
}
