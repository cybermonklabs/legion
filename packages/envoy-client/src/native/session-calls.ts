import { endSent, retryList, startList } from "./follows";
import { handled, isSafe, place, readWanted, reread, standingPlace } from "./mailbox";
import { forget, hostIsDone } from "./row";
import { free, hasWaiting } from "./session-delivery";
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
import { canGo, type Pace, sent } from "./session-waits";

function can(turn: Turn, pace: Pace): boolean {
  if (canGo(pace, turn.now)) return true;
  if (pace.blockedAt === undefined) later(turn, pace.wait?.until);
  return false;
}
export function callList(turn: Turn): void {
  const end = turn.state.end;
  if (
    end !== undefined &&
    (end.sent ||
      turn.now >= end.sendAt ||
      turn.state.follows.due === undefined ||
      !owed(turn.state))
  )
    return;
  if (!can(turn, turn.state.lanes.list)) return;
  const follows =
    turn.state.follows.open === undefined ? turn.state.follows : retryList(turn.state.follows);
  const next = startList(follows, turn.now);
  if (next === undefined) {
    for (const word of follows.changes.values()) later(turn, word.until);
    return;
  }
  const { call, version, signIn, topics, changes, ...request } = next.call;
  update(turn, { follows: next.state });
  const number = send(turn, { verb: "list", request }, { kind: "list", list: next.call });
  waiting(turn, "list", number);
}
export function callRead(turn: Turn): void {
  if (turn.state.follows.due !== undefined || turn.state.follows.firstList === undefined) return;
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
    listDue: turn.state.follows.due !== undefined,
    until: turn.state.hostPause,
    gaps: turn.state.gapDemand !== undefined,
  });
  if (demand === undefined) {
    later(turn, turn.state.hostPause);
    if (typeof turn.state.mailbox.rest === "object") later(turn, turn.state.mailbox.rest.until);
    return;
  }
  const { version, otherStore, ...request } = demand;
  update(turn, {
    attempts: turn.state.attempts.filter(
      (attempt) => attempt.kind !== "mail" || attempt.read.version === demand.version
    ),
  });
  const call = send(turn, { verb: "mail", request }, { kind: "mail", read: demand });
  waiting(turn, "mail", call);
  const reason =
    turn.state.mailbox.reading !== "stands"
      ? "from-place"
      : turn.state.gapDemand !== undefined
        ? "gaps"
        : turn.state.mailbox.rest !== "none"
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
export function receiptOf(state: Session) {
  const spot = place(state.mailbox);
  const host = handled(state.mailbox, state.follows.base?.log_id ?? "");
  const newest =
    host === null
      ? null
      : newestHandled(state.handledAnswered, host, state.follows.base?.log_id ?? "");
  const fresh = newest !== state.handledAnswered ? newest : null;
  if (spot === undefined && fresh === null && state.mailbox.savedGaps.length === 0)
    return undefined;
  return { spot: standingPlace(state.mailbox), handled: fresh, gaps: state.mailbox.savedGaps };
}
export function owed(state: Session): boolean {
  return (
    state.refusals.pending.size > 0 ||
    state.attempts.some(({ kind }) => kind === "receipt") ||
    (state.mailbox.reading === "none"
      ? state.mailbox.done.size > 0 || state.mailbox.savedGaps.length > 0
      : receiptOf(state) !== undefined)
  );
}
export function callReceipt(turn: Turn): void {
  if (
    turn.state.mailbox.reading === "none" ||
    turn.state.follows.due !== undefined ||
    turn.state.mailbox.store === undefined ||
    turn.state.end?.sent ||
    !can(turn, turn.state.lanes.receipt)
  )
    return;
  const receipt = receiptOf(turn.state);
  if (receipt === undefined) return;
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
  const call = send(turn, { verb: "receipt", request }, { kind: "receipt", request });
  waiting(turn, "receipt", call);
}
export function callRefusals(turn: Turn): void {
  if (
    turn.state.mailbox.reading === "none" ||
    turn.state.follows.due !== undefined ||
    turn.state.end?.sent
  )
    return;
  const pending = new Map(turn.state.refusals.pending);
  for (const [messageId, value] of pending) {
    if (!can(turn, value)) continue;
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
    pending.set(messageId, { store: value.store, spot: value.spot, reason: value.reason, ...pace });
    later(turn, pace.wait?.until);
  }
  update(turn, { refusals: { ...turn.state.refusals, pending } });
}
export function callEnds(turn: Turn): void {
  let end = turn.state.end;
  if (end === undefined || turn.now >= end.last) return;
  if (!end.sent) {
    if (turn.state.up && turn.now >= end.sendAt) {
      callReceipt(turn);
      callRefusals(turn);
    }
    if (turn.now < end.sendAt && (!hostIsDone(turn.state.row) || owed(turn.state))) {
      later(turn, end.sendAt);
      return;
    }
    end = {
      ...end,
      sent: true,
      listId: turn.state.follows.base?.list_id,
      answered: !end.forever || turn.state.follows.base?.list_id === undefined,
    };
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
  waiting(turn, "end", call, 250);
}
