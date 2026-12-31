import { elsewhereUntil, noListUntil } from "./elsewhere";
import {
  hasReceiptLeft,
  heldUntil,
  isAskedAgain,
  LAST_CALLS_MS,
  owesReceipt,
  unsettled,
} from "./ending-owed";
import { type Facts, UNREAD } from "./facts";
import type { Host } from "./host";
import { isUnread } from "./mailbox";
import { duePlace } from "./receipts";
import { startOwed } from "./restoration";
import type { SessionAnswer, SessionRequest } from "./types";
import { waitsFor, waitUntil } from "./waits";
import type { Outcome } from "./ways";

/** @internal The host has ended the session for good, or only stopped the program: when it said so, and by when its bound is over. `isOut` is true once the
 * end of the list has gone out, or the end of the presence where no list can be named. */
export interface Ending {
  readonly at: number;
  readonly until: number;
  readonly isStop: boolean;
  readonly isOut: boolean;
  /** @internal The newest try of a list that has had a definite answer since. */
  readonly heard: number;
}

/** @internal A definite answer to a list ends the wait of the end for this try and for the older ones. */
export const heardOf = ({ ending }: Facts, call: number): Ending | undefined =>
  ending && { ...ending, heard: Math.max(ending.heard, call) };

const isSigningIn = ({ open }: Facts, heard = 0): boolean =>
  [...open].some(
    ([call, { id, request }]) =>
      call > heard &&
      id !== UNREAD &&
      request.verb === "list" &&
      !("end" in request.request) &&
      request.request.start
  );

const isEarly = ({ at, isOut, until }: Ending, now: number): boolean =>
  !isOut && now < (at + until) / 2 && until - now > LAST_CALLS_MS;

/** @internal Whether a receipt or a refusal that can go now has never gone out. A refusal under either number of a message says enough,
 * and none goes before the present reading has shown its number: a copy from before that reading does not count. */
function isUnsaid(facts: Facts, host: Host, now: number): boolean {
  const { confirmedPlace, had, heard, open, pageThrough, refusing, settled, store, taken } = facts;
  if (facts.isCut || pageThrough === undefined || facts.droppedThrough > 0 || startOwed(facts))
    return false;
  const sentSeqs = new Set(
    [...refusing.values()].flatMap((one) => (one.store === store ? [one.seq] : []))
  );
  const isSent = (id: string) =>
    facts.copies.some(
      (one) => one.store === store && one.copy.message_id === id && sentSeqs.has(one.copy.seq)
    );
  const isBefore = (id: string, seq: bigint) =>
    facts.copies.some((one) => one.isBefore && one.copy.message_id === id && one.copy.seq === seq);
  const isRefusalLeft = [...taken].some(
    ([id, one]) =>
      one.store === store &&
      one.link === facts.link &&
      ((one.seq <= pageThrough.seq && one.seq <= had.seq) ||
        ((heard.get(id)?.after ?? 0) >= had.since && !isBefore(id, one.seq))) &&
      host.refused.has(id) &&
      !settled.has(id) &&
      !sentSeqs.has(one.seq) &&
      !isSent(id)
  );
  if (isRefusalLeft && elsewhereUntil(facts, "refuse", store).most <= now) return true;
  const { low, sent } = facts.receipts;
  return (
    low === undefined &&
    !facts.bad.has("receipt") &&
    heldUntil(facts, "receipt", "receipt").most <= now &&
    ![...open.values()].some(({ request }) => request.verb === "receipt") &&
    duePlace(facts) > (sent > confirmedPlace ? sent : confirmedPlace)
  );
}

function leftFaults(facts: Facts, ending: Ending, host: Host, now: number): readonly string[] {
  if (ending.isOut) return [];
  if (isEarly(ending, now))
    return hasReceiptLeft(facts, host, ending.until - LAST_CALLS_MS)
      ? ["end: the end goes out before a receipt or a refusal that can still go"]
      : [];
  return isUnsaid(facts, host, now)
    ? ["end: the end goes out, and a receipt or a refusal that can go has never gone out"]
    : [];
}

export function endingFaults(
  facts: Facts,
  request: SessionRequest,
  host: Host,
  now: number
): { readonly ending: Ending | undefined; readonly faults: readonly string[] } {
  const { ending, newestListId } = facts;
  if (ending === undefined) return { ending, faults: [] };
  if (request.verb !== "list")
    return {
      ending,
      faults: ending.isOut ? ["end: another call goes out after the end of the session"] : [],
    };
  if (!("end" in request.request)) {
    const mayGo = ending.isStop && !ending.isOut;
    return {
      ending,
      faults: mayGo ? [] : ["end: a list goes out after the host has ended the session"],
    };
  }
  const faults = ending.isStop ? ["end: a stop of the program ends the list"] : [];
  if (request.request.list_id !== newestListId)
    faults.push("end: the end names another list than the newest that an answer has named");
  if (isEarly(ending, now) && isSigningIn(facts, ending.heard))
    faults.push("end: the end goes out before the answer to a sign-in that is out");
  faults.push(...leftFaults(facts, ending, host, now));
  return { ending: { ...ending, isOut: true }, faults };
}

/** @internal Nothing that still comes after the end counts, but the host hears once that the service calls the end malformed. */
export function endAnswered(
  facts: Facts,
  call: number,
  answer: SessionAnswer,
  { verb, request }: SessionRequest
): Facts {
  const isMalformed = "refusal" in answer && answer.refusal.code === "bad_request";
  return isMalformed && verb === "list" && "end" in request
    ? { ...facts, bad: new Map(facts.bad).set(verb, call) }
    : facts;
}

/** @internal The presence ends beside the end of the list, or alone where the program only stops or no answer has named a list. */
export function presenceEnds(facts: Facts, host: Host, now: number): Outcome {
  const { ending, newestListId } = facts;
  if (ending === undefined || (newestListId !== undefined && !ending.isStop))
    return { facts, faults: [] };
  return {
    facts: { ...facts, ending: { ...ending, isOut: true } },
    faults: ending.isStop ? leftFaults(facts, ending, host, now) : [],
  };
}

/** @internal With no sign-in, call of the host, receipt or refusal open or owed, nothing is left that the end may wait for. The read of
 * another mailbox goes after the sign-in that is owed where the program only stops, and one that the service refuses goes again with a
 * regular heartbeat, which may come before the bound. */
export function endDemands(facts: Facts, host: Host, now: number): readonly string[] {
  const { ending, newestListId, open } = facts;
  if (ending === undefined || ending.isOut || newestListId === undefined) return [];
  if (now >= ending.until) return ["end: the end of the list waits beyond the bound"];
  const isBusy =
    host.open.length > 0 ||
    unsettled(facts).length > 0 ||
    isAskedAgain(facts) ||
    owesReceipt(facts, host, ending.until) ||
    (isUnread(facts) &&
      (facts.bad.has("mail") ||
        (ending.isStop && startOwed(facts)) ||
        (now < noListUntil(facts) && noListUntil(facts) < ending.until) ||
        waitsFor(facts, "mail").some((wait) => waitUntil(wait) < ending.until) ||
        [...open.values()].some(({ request }) => request.verb === "mail")));
  return isBusy || isSigningIn(facts)
    ? []
    : ["end: the end of the list waits for something else than a sign-in that is out"];
}
