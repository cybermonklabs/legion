import type { SessionGapId } from "@legion/contracts/envoy-native";
import {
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
import { finishedGiven } from "./given-again";
import { NO_LIST_ROW, rowPause, rowSent } from "./list-row";
import { isLossOpen, knows } from "./lost-projects";
import {
  handled,
  hasLeftOut,
  hasMoreToRead,
  isFinishedAhead,
  isGapNew,
  isPlaceNew,
  isReadHeard,
  isReadingBehind,
  isSafe,
  isWaiting,
  nameGaps,
  pageWait,
  place,
  type ReadCall,
  readSent,
  reread,
  sendPlace,
} from "./mailbox";
import {
  allOf,
  inEach,
  isAnyRead,
  isCovered,
  readOfAll,
  standingPlaces,
  storeOf,
} from "./other-mailboxes";
import { nextNameAt } from "./replaced-names";
import { isInMemory, readAgain } from "./row";
import { hasWaiting, isFreeToRead } from "./session-delivery";
import { elsewhereUntil, named } from "./session-elsewhere";
import { isRoomWanted, receiptForRoom } from "./session-full-record";
import { forgetMail } from "./session-moves";
import { isGapBeingSaved } from "./session-news";
import { numbered, paced, type Refusal } from "./session-refusals";
import {
  type Attempt,
  isHeldElsewhere,
  lane,
  later,
  newestHandled,
  type ReceiptRequest,
  type Session,
  send,
  type Turn,
  update,
  waiting,
} from "./session-state";
import { canGo, heldUp, idle, opened, type Pace, regular, sent, wanted } from "./session-waits";
import { PAUSES } from "./wait";

/** @internal The service works on a list for up to 9 seconds and then names a pause, so a sooner try has the same work done twice. */
const LIST_PAUSES = { ...PAUSES, first: 10_000 };

export function can(turn: Turn, pace: Pace): boolean {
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
    later(turn, nextNameAt(follows.names));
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
  waiting(turn, "list", number, LIST_PAUSES);
}

function readNow(turn: Turn, read: ReadCall): ReadCall | undefined {
  const { mailbox_id: store, reach, ...unnamed } = read;
  if (store === undefined || !isHeldElsewhere(turn, { kind: "mail", store })) return read;
  return isAnyRead(turn.state) ? undefined : unnamed;
}

/** @internal Once the host has ended the session no sign-in for another log goes any more, so it holds no page that a receipt waits for. */
const isReadHeld = ({ end, follows }: Session): boolean =>
  isMailHeld(follows) &&
  (!end?.forever || follows.firstList === undefined || follows.lostList !== undefined);

/** @internal All mail is read again, so that it keeps its order. A session that ends leaves its waiting mail out on purpose. */
function readLeftOut(turn: Turn): void {
  const { end, follows, refusals, row } = turn.state;
  if (end !== undefined || isLossOpen(follows.projects)) return;
  const held = new Set(row.entries.filter(isInMemory).map(({ key }) => key));
  const isHeld = (id: string): boolean =>
    held.has(id) || refusals.pending.has(id) || knows(follows.projects, id);
  if (!allOf(turn.state).some((one) => hasLeftOut(one, isHeld))) return;
  update(turn, {
    ...inEach(turn.state, reread),
    row: readAgain(row, (item) => "mail" in item),
  });
}

/** @internal What only the heartbeat, a refusal or the answer to a receipt tells of. */
const flagged = (state: Session) => ({
  gaps: state.gapDemand !== undefined || isRoomWanted(state),
  givenAgain: state.again.owed !== undefined,
});

export function callRead(turn: Turn): void {
  const { end } = turn.state;
  if (
    end !== undefined &&
    ((isAnyRead(turn.state) && !isPageOwed(turn.state)) || !owed(turn.state))
  )
    return;
  if (!can(turn, turn.state.lanes.mail)) return;
  readLeftOut(turn);
  const isHeld = isReadHeld(turn.state);
  const demand = readOfAll(turn.state, {
    now: turn.now,
    isFree: isFreeToRead(turn.state),
    hasWaiting: end === undefined && hasWaiting(turn.state),
    listDue: isHeld && !isRoomWanted(turn.state),
    until: end === undefined ? turn.state.hostPause : undefined,
    ...flagged(turn.state),
  });
  if (demand === undefined) {
    later(turn, turn.state.hostPause);
    later(turn, pageWait(turn.state.mailbox));
    return;
  }
  const next = readNow(turn, demand);
  if (next === undefined) return;
  const read = isHeld ? { ...next, isBeforeSignIn: true as const } : next;
  const { moment, isFirst, isBeforeSignIn, why, ...request } = read;
  update(turn, { mailbox: readSent(turn.state.mailbox, read, turn.now) });
  const call = send(turn, { verb: "mail", request }, { kind: "mail", read });
  waiting(turn, "mail", call);
  const { counters } = turn.state;
  const reads = { ...counters.reads, [why]: (counters.reads[why] ?? 0) + 1 };
  update(turn, { counters: { ...counters, reads } });
}

const confirmable = ({ follows, mailbox }: Session): readonly SessionGapId[] =>
  mailbox.savedGaps.filter((gap) => !isGapBeingSaved(follows, gap));

type Receipt = Omit<ReceiptRequest, "mailbox_id" | "log_id">;

/** @internal What the host has finished, also where the receipt for it still waits for the first page. */
function finished(state: Session): Receipt | undefined {
  const isPlaceOwed = allOf(state).some((one) => place(one) !== undefined);
  const host = handled(state.mailbox, state.follows.base?.log_id);
  const newest = newestHandled(state.handledAnswered, host, state.follows.base?.log_id ?? "");
  const fresh = newest !== state.handledAnswered ? newest : null;
  const gaps = confirmable(state);
  const givenAgain = finishedGiven(state.again);
  if (!isPlaceOwed && fresh === null && gaps.length + givenAgain.length === 0) return undefined;
  return { places: standingPlaces(state), handled: fresh, gaps, given_again: givenAgain };
}

function receiptOf(state: Session): ReceiptRequest | undefined {
  const forRoom = receiptForRoom(state, confirmable(state));
  const { store } = state.mailbox;
  if (store === undefined || !isAnyRead(state)) return forRoom;
  if (forRoom !== undefined && forRoom.mailbox_id !== store) return forRoom;
  if (forRoom?.gaps.some((gap) => isGapNew(state.mailbox, gap))) return forRoom;
  const receipt = finished(state);
  const log_id = state.follows.base?.log_id ?? state.mailbox.number.log_id;
  return receipt && { mailbox_id: store, log_id, ...receipt };
}

const isPlaceNewIn = (state: Session, { places }: Receipt): boolean =>
  allOf(state).some((one) => places.has(one.session) && isPlaceNew(one));

const isNews = (state: Session, receipt: Receipt | undefined): boolean =>
  receipt !== undefined &&
  (receipt.handled !== null ||
    receipt.gaps.some((gap) => isGapNew(state.mailbox, gap)) ||
    isPlaceNewIn(state, receipt));

function hasReceipt(state: Session): boolean {
  if (isAnyRead(state)) return receiptOf(state) !== undefined;
  if (confirmable(state).length + finishedGiven(state.again).length > 0) return true;
  return [...state.mailbox.identities.values()].some(
    ({ completed, numbers }) => completed !== undefined && !isCovered(state, numbers)
  );
}

const opensAt = (pace: Pace): number => regular(pace, -Infinity).wait?.until ?? -Infinity;

const isRefusalInTime = ({ elsewhere, end }: Session, refusal: Refusal): boolean =>
  Math.max(
    opensAt(refusal),
    elsewhereUntil(elsewhere, { kind: "refuse", store: storeOf(refusal.store) })
  ) <= (end?.sendAt ?? Infinity);

const isReceiptInTime = ({ elsewhere, end, lanes, mailbox: { store = "" } }: Session): boolean =>
  Math.max(opensAt(lanes.receipt), elsewhereUntil(elsewhere, { kind: "receipt", store })) <=
  (end?.sendAt ?? Infinity);

/** @internal A session that ends reads on for a receipt or a refusal that only a further page lets go. */
function isPageOwed(state: Session): boolean {
  const { refusals } = state;
  const shown = numbered(refusals, state);
  const behind = allOf(state).filter((one) => one.reading === "none" || isReadingBehind(one));
  return (
    isAnyRead(state) &&
    behind.length > 0 &&
    isFreeToRead(state) &&
    ((behind.some(isFinishedAhead) && isReceiptInTime(state)) ||
      [...refusals.pending].some(([id, one]) => !shown.has(id) && isRefusalInTime(state, one)))
  );
}

export function owed(state: Session): boolean {
  const { attempts, elsewhere, end, lanes, mailbox, refusals } = state;
  const isRead = isAnyRead(state);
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
  if (!isRead && !canRead) return false;
  if (canRead && isPageOwed(state)) return true;
  const isPlaceOut = attempts.some(
    (open) =>
      open.kind === "receipt" &&
      allOf(state).some(
        ({ answered, session }) =>
          (open.request.places.get(session)?.seq ?? -1n) > (answered?.seq ?? -1n)
      )
  );
  const shown = numbered(refusals, state);
  const canShow = (id: string): boolean => !isRead || shown.has(id);
  return (
    [...refusals.pending].some(
      ([id, refusal]) =>
        (canShow(id) && isRefusalInTime(state, shown.get(id) ?? refusal)) ||
        attempts.some((open) => open.kind === "refuse" && open.messageId === id)
    ) ||
    isPlaceOut ||
    (hasReceipt(state) &&
      ((!isHeld &&
        (goes(lanes.receipt) ||
          (lanes.receipt.hold === "repair" && isNews(state, finished(state))))) ||
        isOut("receipt")))
  );
}

export const isReadOwed = (state: Session): boolean =>
  readOfAll(state, { now: Infinity, isFree: true, ...flagged(state) }) !== undefined;

const isMoreWaiting = ({ mailbox, gapDemand, again }: Session): boolean =>
  gapDemand !== undefined || again.owed !== undefined || hasMoreToRead(mailbox);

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
  const receipt = receiptOf(turn.state);
  if (receipt === undefined) return;
  const naming = { kind: "receipt", store: receipt.mailbox_id } as const;
  if (isHeldElsewhere(turn, naming)) return;
  if (turn.state.lanes.receipt.hold === "repair" && isPlaceNewIn(turn.state, receipt))
    lane(turn, "receipt", {});
  if (
    !(turn.state.lanes.receipt.hold === "repair" && isNews(turn.state, receipt)) &&
    !can(turn, turn.state.lanes.receipt)
  )
    return;
  const row = turn.state.row.entries.flatMap(({ item }) =>
    "mail" in item ? [{ id: item.mail.message_id, store: item.store, spot: item.mail }] : []
  );
  const refusals = numbered(turn.state.refusals, turn.state);
  const unsafe = allOf(turn.state).filter((one) => {
    const spot = receipt.places.get(one.session);
    return spot !== undefined && !isSafe(one, row, refusals, spot);
  });
  if (unsafe.length > 0) {
    const pace = sent(turn.state.lanes.receipt, 0, turn.now, turn.random);
    lane(turn, "receipt", pace);
    turn.acts.push({ kind: "line", what: "unsafe-receipt", since: turn.now });
    later(turn, pace.wait?.until);
    if (unsafe.every(({ reading }) => reading === "again")) return;
    update(turn, {
      ...inEach(turn.state, reread),
      row: forgetMail(turn.state.row),
      hostPause: pace.wait?.until,
    });
    return;
  }
  const sentPlaces = inEach(turn.state, (one) => sendPlace(one, receipt.places.get(one.session)));
  update(turn, { ...sentPlaces, mailbox: nameGaps(sentPlaces.mailbox, receipt.gaps) });
  const call = send(
    turn,
    { verb: "receipt", request: receipt },
    { kind: "receipt", request: receipt }
  );
  update(turn, { elsewhere: named(turn.state.elsewhere, naming) });
  waiting(turn, "receipt", call);
}

export function callRefusals(turn: Turn): void {
  if (!isAnyRead(turn.state)) return;
  const shown = numbered(turn.state.refusals, turn.state);
  const refusals = paced(turn.state.refusals, (value, messageId) => {
    const at = shown.get(messageId);
    if (at === undefined) return value;
    const naming = { kind: "refuse", store: storeOf(at.store) } as const;
    if (isHeldElsewhere(turn, naming) || !can(turn, value)) return value;
    const call = send(
      turn,
      {
        verb: "refuse",
        request: {
          mailbox_id: naming.store,
          session: at.session,
          seq: at.spot.seq,
          reason: value.reason,
        },
      },
      { kind: "refuse", messageId, store: at.store }
    );
    update(turn, { elsewhere: named(turn.state.elsewhere, naming) });
    const pace = sent(value, call, turn.now, turn.random);
    later(turn, pace.wait?.until);
    return { ...pace, store: at.store };
  });
  update(turn, { refusals });
}
