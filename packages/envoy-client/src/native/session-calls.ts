import type { SessionGapId } from "@legion/contracts/envoy-native";
import {
  endSent,
  type Follows,
  isListHeldBack,
  isListWanted,
  isMailHeld,
  isPassive,
  passiveListAt,
  retryList,
  signInFirst,
  startList,
  startPart,
} from "./follows";
import { NO_LIST_ROW, rowPause, rowSent } from "./list-row";
import {
  handled,
  hasMoreToRead,
  isFinishedAhead,
  isGapNew,
  isPlaceNew,
  isReadingBehind,
  isReadHeard,
  isSafe,
  isWaiting,
  nameGaps,
  pageWait,
  place,
  type ReadCall,
  readSent,
  readWanted,
  reread,
  sendPlace,
  standingPlace,
} from "./mailbox";
import { hostIsDone } from "./row";
import { forgetMail, free, hasWaiting } from "./session-delivery";
import { elsewhereUntil, named } from "./session-elsewhere";
import { isGapBeingSaved } from "./session-news";
import { numbered, paced, type Refusal } from "./session-refusals";
import {
  type Attempt,
  isHeldElsewhere,
  lane,
  later,
  newestHandled,
  type Session,
  send,
  type Turn,
  update,
  waiting,
} from "./session-state";
import {
  canGo,
  endingBy,
  heldUp,
  idle,
  opened,
  type Pace,
  regular,
  sent,
  wanted,
} from "./session-waits";

const END_AGAIN_MS = 250;
const LAST_ANSWER_MS = 1_000;

function can(turn: Turn, pace: Pace): boolean {
  if (canGo(pace, turn.now)) return true;
  if (pace.hold !== "blocked") later(turn, pace.wait?.until);
  return false;
}

export function callList(turn: Turn): void {
  if (turn.state.awaitsHandled) return;
  const end = turn.state.end;
  if (end !== undefined && (end.forever || !isMailHeld(turn.state.follows) || !owed(turn.state)))
    return;
  const isDue = can(turn, turn.state.lanes.list);
  if (!isMailHeld(turn.state.follows) && !can(turn, turn.state.lost.pace ?? {})) return;
  const follows = retryList(turn.state.follows);
  const { listRow } = turn.state;
  const due = startList(follows, turn.now);
  if (due === undefined) {
    for (const word of follows.changes.values()) later(turn, word.until);
    later(turn, passiveListAt(follows, turn.now));
    return;
  }
  const asked = signInFirst(follows, turn.now);
  if (asked !== undefined) {
    if (asked === follows) return;
    update(turn, { follows: asked });
    turn.acts.push({ kind: "sign-in-again" });
    return;
  }
  const isHeld = ({ call }: NonNullable<ReturnType<typeof startList>>): boolean =>
    !isPassive(follows, turn.now) && !can(turn, rowPause(listRow, call) ?? {});
  const next = isHeld(due) ? startPart(follows, due.call, turn.now) : due;
  if (!isDue || next === undefined || (next !== due && isHeld(next))) return;
  const { call, version, sentAt, over, savedNews, debts, changes, notices, ...request } = next.call;
  update(turn, { follows: next.state, listRow: rowSent(listRow, next.call, turn.now) });
  const number = send(turn, { verb: "list", request }, { kind: "list", list: next.call });
  waiting(turn, "list", number);
}

function readNow(turn: Turn, read: ReadCall): ReadCall | undefined {
  const { mailbox_id: store, reach, ...unnamed } = read;
  if (store === undefined || !isHeldElsewhere(turn, { kind: "mail", store })) return read;
  return turn.state.mailbox.reading === "none" ? unnamed : undefined;
}

/** @internal Once the host has ended the session no sign-in for another log goes any more, so it holds no page that a receipt waits for. */
const isReadHeld = ({ end, follows }: Session): boolean =>
  isMailHeld(follows) &&
  (!end?.forever || follows.firstList === undefined || follows.lostList !== undefined);

export function callRead(turn: Turn): void {
  const { end, mailbox } = turn.state;
  if (
    end !== undefined &&
    ((mailbox.reading !== "none" && !isPageOwed(turn.state)) || !owed(turn.state))
  )
    return;
  if (!can(turn, turn.state.lanes.mail)) return;
  const demand = readWanted(turn.state.mailbox, {
    now: turn.now,
    isFree: free(turn.state),
    hasWaiting: end === undefined && hasWaiting(turn.state),
    listDue: isReadHeld(turn.state),
    until: end === undefined ? turn.state.hostPause : undefined,
    gaps: turn.state.gapDemand !== undefined,
  });
  if (demand === undefined) {
    later(turn, turn.state.hostPause);
    later(turn, pageWait(turn.state.mailbox));
    return;
  }
  const read = readNow(turn, demand);
  if (read === undefined) return;
  const { moment, isFirst, why, ...request } = read;
  update(turn, { mailbox: readSent(turn.state.mailbox, read, turn.now) });
  const call = send(turn, { verb: "mail", request }, { kind: "mail", read });
  waiting(turn, "mail", call);
  const { counters } = turn.state;
  const reads = { ...counters.reads, [why]: (counters.reads[why] ?? 0) + 1 };
  update(turn, { counters: { ...counters, reads } });
}

const confirmable = ({ follows, mailbox }: Session): readonly SessionGapId[] =>
  mailbox.savedGaps.filter((gap) => !isGapBeingSaved(follows, gap));

function receiptOf(state: Session) {
  const spot = place(state.mailbox);
  const host = handled(state.mailbox, state.follows.base?.log_id);
  const newest = newestHandled(state.handledAnswered, host, state.follows.base?.log_id ?? "");
  const fresh = newest !== state.handledAnswered ? newest : null;
  const gaps = confirmable(state);
  if (spot === undefined && fresh === null && gaps.length === 0) return undefined;
  return { spot: standingPlace(state.mailbox), handled: fresh, gaps };
}

function hasNews(state: Session): boolean {
  const receipt = receiptOf(state);
  return (
    receipt !== undefined &&
    (receipt.handled !== null ||
      receipt.gaps.some((gap) => isGapNew(state.mailbox, gap)) ||
      isPlaceNew(state.mailbox))
  );
}

function hasReceipt(state: Session): boolean {
  const { answered, identities, reading, store } = state.mailbox;
  if (reading !== "none") return receiptOf(state) !== undefined;
  if (confirmable(state).length > 0) return true;
  return [...identities.values()].some(
    ({ completed, numbers }) =>
      completed !== undefined &&
      [...numbers].some(([name, seq]) => name !== store || seq > (answered?.seq ?? -1n))
  );
}

const opensAt = (pace: Pace): number => regular(pace, -Infinity).wait?.until ?? -Infinity;

const isRefusalInTime = ({ elsewhere, end }: Session, refusal: Refusal): boolean =>
  Math.max(opensAt(refusal), elsewhereUntil(elsewhere, { kind: "refuse", store: refusal.store })) <=
  (end?.sendAt ?? Infinity);

const isReceiptInTime = ({ elsewhere, end, lanes, mailbox: { store = "" } }: Session): boolean =>
  Math.max(opensAt(lanes.receipt), elsewhereUntil(elsewhere, { kind: "receipt", store })) <=
  (end?.sendAt ?? Infinity);

/** @internal A session that ends reads on for a receipt or a refusal that only a further page lets go. */
function isPageOwed(state: Session): boolean {
  const { mailbox, refusals } = state;
  const shown = numbered(refusals, mailbox);
  return (
    mailbox.reading !== "none" &&
    isReadingBehind(mailbox) &&
    free(state) &&
    ((isFinishedAhead(mailbox) && isReceiptInTime(state)) ||
      [...refusals.pending].some(([id, one]) => !shown.has(id) && isRefusalInTime(state, one)))
  );
}

function owed(state: Session): boolean {
  const { attempts, elsewhere, end, follows, lanes, mailbox, name, refusals } = state;
  const { sendAt = Infinity } = end ?? {};
  const isHeld =
    elsewhereUntil(elsewhere, { kind: "receipt", store: mailbox.store ?? "" }) > sendAt;
  const goes = (pace: Pace): boolean => opensAt(pace) <= sendAt;
  const isOut = (which: Attempt["kind"]): boolean => attempts.some(({ kind }) => kind === which);
  const { closedUntil = -Infinity } = lanes.mail;
  const isReadOut = attempts.some(
    (open) => open.kind === "mail" && (open.read.moment > mailbox.readsFrom || closedUntil < sendAt)
  );
  const canRead =
    (!isReadHeld(state) || opensAt(lanes.list) < sendAt || isOut("list")) &&
    (Math.max(opensAt(lanes.mail), pageWait(mailbox) ?? 0) < sendAt || isReadOut);
  if (mailbox.reading === "none" && !canRead) return false;
  if (canRead && isPageOwed(state)) return true;
  const isPlaceOut = attempts.some(
    (open) =>
      open.kind === "receipt" &&
      (open.request.places.get(name)?.seq ?? -1n) > (mailbox.answered?.seq ?? -1n)
  );
  const shown = numbered(refusals, mailbox);
  const canShow = (id: string): boolean => mailbox.reading === "none" || shown.has(id);
  return (
    [...refusals.pending].some(
      ([id, refusal]) =>
        (canShow(id) && isRefusalInTime(state, refusal)) ||
        attempts.some((open) => open.kind === "refuse" && open.messageId === id)
    ) ||
    isPlaceOut ||
    (hasReceipt(state) &&
      ((!isHeld && (goes(lanes.receipt) || (lanes.receipt.hold === "repair" && hasNews(state)))) ||
        isOut("receipt")))
  );
}

export const isReadOwed = ({ mailbox, gapDemand }: Session): boolean =>
  readWanted(mailbox, { now: Infinity, isFree: true, gaps: gapDemand !== undefined }) !== undefined;

const isMoreWaiting = ({ mailbox, gapDemand }: Session): boolean =>
  gapDemand !== undefined || hasMoreToRead(mailbox);

/** @internal A list that only restates the rights waits in no row: it has pauses of its own. */
const isOnlyPassive = (follows: Follows, now: number): boolean =>
  isPassive(follows, Infinity) &&
  passiveListAt(follows, now) > now &&
  !isListHeldBack(follows) &&
  !follows.news.some(({ news }) => news.takenOff.length + news.takenOn.length > 0);

export function restLanes(turn: Turn): void {
  const { follows, listRow, mailbox, lanes } = turn.state;
  const isListDue = isListWanted(follows);
  const wants = {
    list: isListDue || isMailHeld(follows),
    mail: isReadOwed(turn.state),
    receipt: hasReceipt(turn.state),
  };
  if (isWaiting(mailbox, turn.now) && isMoreWaiting(turn.state))
    lane(turn, "mail", heldUp(lanes.mail, turn.now));
  if (isMailHeld(follows) && !isListDue) lane(turn, "list", heldUp(lanes.list, turn.now));
  for (const kind of ["list", "mail", "receipt"] as const) {
    const pace = (wants[kind] ? wanted : idle)(turn.state.lanes[kind], turn.now);
    if (pace !== turn.state.lanes[kind]) lane(turn, kind, pace);
    if (!wants[kind]) later(turn, pace.wait?.until);
  }
  if (
    !isListDue &&
    !isListHeldBack(follows) &&
    turn.state.changedTries + turn.state.lost.tries > 0
  ) {
    if (!turn.state.attempts.some(({ kind }) => kind === "list"))
      lane(turn, "list", opened(turn.state.lanes.list, turn.now));
    update(turn, { changedTries: 0, lost: { tries: 0 } });
  }
  if (listRow.answered !== undefined && isOnlyPassive(follows, turn.now))
    update(turn, { listRow: NO_LIST_ROW });
  update(turn, {
    attempts: turn.state.attempts.filter(
      (attempt) => attempt.kind !== "mail" || isReadHeard(mailbox, attempt.read, turn.now)
    ),
  });
}

export function callReceipt(turn: Turn): void {
  const { reading, store } = turn.state.mailbox;
  if (reading === "none" || store === undefined) return;
  const receipt = receiptOf(turn.state);
  if (receipt === undefined || isHeldElsewhere(turn, { kind: "receipt", store })) return;
  if (turn.state.lanes.receipt.hold === "repair" && isPlaceNew(turn.state.mailbox))
    lane(turn, "receipt", {});
  if (
    !(turn.state.lanes.receipt.hold === "repair" && hasNews(turn.state)) &&
    !can(turn, turn.state.lanes.receipt)
  )
    return;
  const row = turn.state.row.entries.flatMap(({ item }) =>
    "mail" in item ? [{ id: item.mail.message_id, store: item.store, spot: item.mail }] : []
  );
  const refusals = numbered(turn.state.refusals, turn.state.mailbox);
  if (!isSafe(turn.state.mailbox, row, refusals, receipt.spot)) {
    const pace = sent(turn.state.lanes.receipt, 0, turn.now, turn.random);
    lane(turn, "receipt", pace);
    turn.acts.push({ kind: "line", what: "unsafe-receipt", since: turn.now });
    later(turn, pace.wait?.until);
    if (turn.state.mailbox.reading === "again") return;
    update(turn, {
      mailbox: reread(turn.state.mailbox),
      row: forgetMail(turn.state.row),
      hostPause: pace.wait?.until,
    });
    return;
  }
  const request = {
    mailbox_id: store,
    log_id: turn.state.follows.base?.log_id ?? turn.state.mailbox.number.log_id,
    places: new Map(receipt.spot === undefined ? [] : [[turn.state.name, receipt.spot]]),
    handled: receipt.handled,
    gaps: receipt.gaps,
    given_again: [],
  };
  update(turn, { mailbox: nameGaps(sendPlace(turn.state.mailbox, receipt.spot), receipt.gaps) });
  const call = send(turn, { verb: "receipt", request }, { kind: "receipt", request });
  update(turn, { elsewhere: named(turn.state.elsewhere, { kind: "receipt", store }) });
  waiting(turn, "receipt", call);
}

export function callRefusals(turn: Turn): void {
  if (turn.state.mailbox.reading === "none") return;
  const shown = numbered(turn.state.refusals, turn.state.mailbox);
  const refusals = paced(turn.state.refusals, (value, messageId) => {
    const spot = shown.get(messageId)?.spot;
    const isHeld = isHeldElsewhere(turn, { kind: "refuse", store: value.store });
    if (spot === undefined || isHeld || !can(turn, value)) return value;
    const call = send(
      turn,
      {
        verb: "refuse",
        request: {
          mailbox_id: value.store,
          session: turn.state.name,
          seq: spot.seq,
          reason: value.reason,
        },
      },
      { kind: "refuse", messageId, store: value.store }
    );
    update(turn, {
      elsewhere: named(turn.state.elsewhere, { kind: "refuse", store: value.store }),
    });
    const pace = sent(value, call, turn.now, turn.random);
    later(turn, pace.wait?.until);
    return pace;
  });
  update(turn, { refusals });
}

/** @internal The first page of this connection comes once this list is stored, and no sign-in is owed beside it. */
const isListForRightsOut = ({ attempts, follows: { debts } }: Session): boolean =>
  debts.rights !== undefined &&
  debts.start === undefined &&
  attempts.some((open) => open.kind === "list" && open.list.debts.rights === debts.rights);

function hurry(turn: Turn, sendAt: number): void {
  const lastTryAt = sendAt - LAST_ANSWER_MS;
  if (turn.now + END_AGAIN_MS > lastTryAt) return;
  const { attempts, lanes, refusals } = turn.state;
  const isOut = ({ wait }: Pace): boolean => attempts.some(({ call }) => call === wait?.call);
  const cut = (pace: Pace): Pace =>
    isOut(pace) || pace.hold === "repair" ? pace : endingBy(pace, lastTryAt);
  lane(turn, "receipt", cut(lanes.receipt));
  update(turn, { refusals: paced(refusals, cut) });
}

export function callEnds(turn: Turn): void {
  let end = turn.state.end;
  if (end === undefined) return;
  if (!end.sent) {
    hurry(turn, end.sendAt);
    if (turn.now >= end.sendAt) {
      callRefusals(turn);
      callReceipt(turn);
    }
    const isSigningIn =
      end.forever &&
      turn.state.attempts.some((attempt) => attempt.kind === "list" && attempt.list.start);
    const canSend =
      turn.state.mailbox.reading !== "none" ||
      !end.forever ||
      !isMailHeld(turn.state.follows) ||
      isListForRightsOut(turn.state);
    if (
      turn.now < end.sendAt &&
      (end.awaitsRoles ||
        isSigningIn ||
        !hostIsDone(turn.state.row) ||
        (canSend && owed(turn.state)))
    ) {
      later(turn, end.sendAt);
      return;
    }
    const listId = turn.state.follows.newestList?.id;
    end = { ...end, sent: true, listId, answered: !end.forever || listId === undefined };
    update(turn, {
      end,
      follows: endSent(turn.state.follows),
      attempts: turn.state.attempts.filter(({ kind }) => kind !== "list" && kind !== "mail"),
    });
    turn.acts.push({ kind: "end-presence" });
  }
  if (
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
