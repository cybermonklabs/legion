import type { SessionListResult } from "@legion/contracts/envoy-native";
import { endSent, isMailHeld } from "./follows";
import { isAnyRead } from "./other-mailboxes";
import { hostIsDone } from "./row";
import { allEntries } from "./session-again";
import { callReceipt, callRefusals, can, owed } from "./session-calls";
import { paced } from "./session-refusals";
import {
  type Attempt,
  lane,
  later,
  outdate,
  remove,
  type Session,
  type SessionEvent,
  send,
  type Turn,
  update,
  waiting,
} from "./session-state";
import { endingBy, type Pace } from "./session-waits";
import type { Pauses } from "./wait";

/** @internal How long before its bound an end sends the ends of the presence and the list. */
export const TIME_FOR_ENDS_MS = 2_000;
const END_AGAIN_MS = 250;
const END_PAUSES: Pauses = { first: END_AGAIN_MS, most: END_AGAIN_MS };
const LAST_ANSWER_MS = 1_000;

export function hasEnded({ end }: Session, now: number): boolean {
  return end !== undefined && (now >= end.last || (end.presence && end.answered));
}

export function takeEnd(
  turn: Turn,
  event: Extract<SessionEvent, { readonly kind: "close" | "end" }>
): void {
  if (hasEnded(turn.state, turn.now)) return;
  const { end } = turn.state;
  const last = Math.min(end?.last ?? Infinity, turn.now + event.withinMs);
  const sendAt = Math.max(turn.now, last - TIME_FOR_ENDS_MS);
  const isForever = event.kind === "end";
  const isReplaced = event.kind === "end" && event.isReplaced === true;
  update(turn, {
    end:
      end === undefined
        ? {
            forever: isForever,
            last,
            sendAt,
            sent: false,
            answered: false,
            presence: false,
            awaitsRoles: true,
            awaitsHost: !isReplaced,
          }
        : {
            ...end,
            forever: end.forever || isForever,
            answered: isForever && !end.forever ? end.listId === undefined : end.answered,
            last,
            sendAt: Math.min(end.sendAt, sendAt),
            awaitsHost: end.awaitsHost && !isReplaced,
          },
  });
}

/** @internal The first page of this connection comes once this list is stored, and no sign-in is owed beside it. */
const isListForRightsOut = ({ attempts, follows: { debts } }: Session): boolean =>
  debts.rights !== undefined &&
  debts.start === undefined &&
  attempts.some((open) => open.kind === "list" && open.list.debts.rights === debts.rights);

const isSignIn = (attempt: Attempt): boolean => attempt.kind === "list" && attempt.list.start;

/** @internal The program of a replaced session goes on, and something can still keep its mail from the next one: an end without an
 * answer, or a sign-in that the service takes after the ends. */
export const isEndOpen = ({ end, past }: Session, now: number): boolean =>
  end?.awaitsHost === false &&
  (!end.presence ||
    !end.answered ||
    [...past.values()].some(({ attempt, until }) => isSignIn(attempt) && now < until));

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

/** @internal The next session waits for these ends. Nothing is owed any more, so they have two seconds, and a sign-in that is out the
 * first of them. */
function soon(end: NonNullable<Session["end"]>, now: number): NonNullable<Session["end"]> {
  const last = Math.min(end.last, now + TIME_FOR_ENDS_MS);
  return { ...end, last, sendAt: Math.min(end.sendAt, last - LAST_ANSWER_MS) };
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
    const canSend =
      isAnyRead(turn.state) ||
      !end.forever ||
      !isMailHeld(turn.state.follows) ||
      isListForRightsOut(turn.state);
    const isOwing =
      end.awaitsRoles ||
      (end.awaitsHost && !hostIsDone(allEntries(turn.state))) ||
      (canSend && owed(turn.state));
    if (!end.awaitsHost && !isOwing) end = soon(end, turn.now);
    update(turn, { end });
    if (turn.now < end.sendAt && (isOwing || (end.forever && turn.state.attempts.some(isSignIn)))) {
      later(turn, end.sendAt);
      return;
    }
    const listId = turn.state.follows.newestList?.id;
    end = { ...end, sent: true, listId, answered: !end.forever || listId === undefined };
    if (!end.awaitsHost) outdate(turn, isSignIn);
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
  if (turn.now < end.last) lane(turn, "end", {});
  waiting(turn, "end", call, turn.now < end.last ? END_PAUSES : undefined);
}

function endsAnew(turn: Turn): void {
  remove(turn, "end");
  lane(turn, "end", {});
}

export function endAnswered(turn: Turn): void {
  const { end } = turn.state;
  if (end !== undefined) update(turn, { end: { ...end, answered: true } });
  endsAnew(turn);
}

/** @internal A sign-in from before the ends is answered. If it has made a list that no end has named, both ends go once more. */
export function lateSignIn(turn: Turn, call: number, answer: SessionListResult): void {
  const past = new Map(turn.state.past);
  past.delete(call);
  update(turn, { past });
  const { end } = turn.state;
  if (end === undefined || answer.status !== "stored" || answer.list.list_id === end.listId) return;
  const last = Math.max(end.last, turn.now + TIME_FOR_ENDS_MS);
  const listId = answer.list.list_id;
  update(turn, { end: { ...end, last, listId, answered: false, presence: false } });
  endsAnew(turn);
  turn.acts.push({ kind: "end-presence" });
}
