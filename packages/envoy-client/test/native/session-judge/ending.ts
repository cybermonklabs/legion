import { SESSION } from "./context";
import { elsewhereUntil, LONGEST_PART } from "./elsewhere";
import type { Asked, Facts } from "./facts";
import { gapName, type Host } from "./host";
import { isUnread } from "./mailbox";
import { duePlace, pauseOf } from "./receipts";
import { startOwed } from "./restoration";
import { callKey, type SessionAnswer, type SessionRequest } from "./types";
import { longestUntil, surelyWaits, waitsFor, waitUntil } from "./waits";
import type { Outcome } from "./ways";

/** @internal What is left so late goes out at once, and the end with it. */
const LAST_CALLS_MS = 2_000;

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
    ([call, { request }]) =>
      call > heard &&
      request.verb === "list" &&
      !("end" in request.request) &&
      request.request.start
  );

/** @internal The receipts and refusals that are out. The places in the answer to a newer receipt settle the older ones, and any answer that
 * a message is refused settles each refusal of it. */
const unsettled = ({ answeredCalls, open, refusing }: Facts) =>
  [...open].filter(([call, { request }]) =>
    request.verb === "refuse"
      ? refusing.has(callKey(request))
      : request.verb === "receipt" && call > (answeredCalls.get(callKey(request)) ?? 0)
  );

/** @internal A refusal is out again that an older try has settled. The library may have taken that answer for a lost one. */
const isAskedAgain = ({ answeredCalls, open }: Facts): boolean =>
  [...open].some(
    ([call, { request }]) =>
      request.verb === "refuse" && call > (answeredCalls.get(callKey(request)) ?? 0)
  );

/** @internal When a receipt or a refusal can go at the earliest and has to go at the latest: after the wait that the service has named
 * for it, and after its pause where such a call has heard of another mailbox. */
function heldUntil(facts: Facts, kind: "receipt" | "refuse", key: string) {
  const wait = facts.waits.get(key);
  const pause = elsewhereUntil(facts, kind, facts.store);
  return {
    least: Math.max(pause.least, wait === undefined ? 0 : waitUntil(wait)),
    most: Math.max(pause.most, ...waitsFor(facts, key).map(longestUntil)),
  };
}

/** @internal The refusals of the present mailbox that have gone out once and that no answer has settled, and that can go again. */
const refusalsLeft = (facts: Facts, isInTime: (key: string) => boolean): boolean =>
  [...facts.refusing].some(
    ([key, { store }]) => store === facts.store && !facts.bad.has(key) && isInTime(key)
  );

/** @internal Whether the answer to this receipt can still confirm something that the host has handled or saved. A page from the start
 * that has shown a lower place since takes the rest away. */
function confirms(facts: Facts, { request, shown }: Asked): boolean {
  if (request.verb !== "receipt") return true;
  const { gaps, handled, places } = request.request;
  const place = places.get(SESSION)?.seq ?? 0n;
  const counts = shown !== undefined && shown < place ? shown : place;
  const isNews = request.request.mailbox_id !== facts.store || counts > facts.confirmedPlace;
  return (
    (handled !== null && !facts.namedDone.has(handled.message_id)) ||
    gaps.some((gap) => facts.gaps.get(gapName(gap)) === false) ||
    (isNews &&
      [...facts.taken].some(
        ([id, { confirmed, seq, store }]) =>
          store === request.request.mailbox_id &&
          confirmed === undefined &&
          seq <= counts &&
          facts.completed.has(id)
      ))
  );
}

/** @internal Whether a receipt or a refusal for the present mailbox is out that says something new, or a receipt is owed that this
 * connection can still take: for the place once its first page has come, and before that for any message that no answered place
 * has passed. What a pause can hold beyond the bound may be left, and what went out before the mailbox was the present one again. */
function hasReceiptLeft(facts: Facts, until: number): boolean {
  const { completed, confirmedPlace, pageThrough, store, taken } = facts;
  const { low, sent } = facts.receipts;
  const isOut = unsettled(facts).some(([call, asked]) => {
    const { request } = asked.request;
    const isOwn = "mailbox_id" in request && request.mailbox_id === store;
    return isOwn && call > facts.storeFrom && confirms(facts, asked);
  });
  if (isOut) return true;
  if (
    pageThrough !== undefined &&
    refusalsLeft(facts, (key) => heldUntil(facts, "refuse", key).most < until)
  )
    return true;
  if (facts.bad.has("receipt") || heldUntil(facts, "receipt", "receipt").most >= until)
    return false;
  if (
    pageThrough === undefined &&
    waitsFor(facts, "mail").some((one) => longestUntil(one) >= until)
  )
    return false;
  const isTooLate =
    low !== undefined && low.at + pauseOf({ tries: low.most }) * LONGEST_PART >= until;
  if (pageThrough !== undefined)
    return duePlace(facts) > (isTooLate && sent > confirmedPlace ? sent : confirmedPlace);
  return (
    !startOwed(facts) &&
    [...taken].some(([id, { confirmed }]) => confirmed === undefined && completed.has(id))
  );
}

const isEarly = ({ at, isOut, until }: Ending, now: number): boolean =>
  !isOut && now < (at + until) / 2 && until - now > LAST_CALLS_MS;

/** @internal Whether a receipt or a refusal that can go now has never gone out. */
function isUnsaid(facts: Facts, host: Host, now: number): boolean {
  const { confirmedPlace, open, pageThrough, refusing, settled, store, taken } = facts;
  if (facts.isCut || pageThrough === undefined || facts.droppedThrough > 0 || startOwed(facts))
    return false;
  const isSent = (seq: bigint) =>
    [...refusing.values()].some((one) => one.store === store && one.seq === seq);
  const isRefusalLeft = [...taken].some(
    ([id, one]) =>
      one.store === store &&
      one.link === facts.link &&
      host.refused.has(id) &&
      !settled.has(id) &&
      !isSent(one.seq)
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
    return hasReceiptLeft(facts, ending.until)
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

/** @internal Whether answered receipts have named the highest handled copy of each mailbox: what the host has handled last
 * outlives its mailbox. */
function isNamed({ completed, namedDone, taken }: Facts): boolean {
  const last = new Map<string, readonly [string, bigint]>();
  for (const [id, { seq, store }] of taken)
    if (completed.has(id) && seq > (last.get(store)?.[1] ?? -1n)) last.set(store, [id, seq]);
  return [...last.values()].every(([id]) => namedDone.has(id));
}

/** @internal Whether a receipt or a refusal is owed that can go: only the first page of the connection holds them, and while a
 * sign-in is owed none comes, unless the program only stops: then its lists still go. One that waits can go only if its pause ends within the bound. What a receipt said that has heard of
 * another mailbox is still to be said. */
function owesReceipt(facts: Facts, host: Host, until: number): boolean {
  const { confirmedPlace, copies, gaps, pageThrough, store, taken } = facts;
  const { low, sent } = facts.receipts;
  if (pageThrough === undefined && startOwed(facts) && !facts.ending?.isStop) return false;
  if (pageThrough === undefined && surelyWaits(facts).some((one) => waitUntil(one) >= until))
    return false;
  if (pageThrough === undefined && facts.putOff.size === 0 && facts.reached > confirmedPlace)
    return true;
  const { least } = elsewhereUntil(facts, "refuse", store);
  if (
    refusalsLeft(facts, (key) => heldUntil(facts, "refuse", key).least < until) ||
    (least > 0 && least < until && host.refused.size > 0)
  )
    return true;
  if (heldUntil(facts, "receipt", "receipt").least >= until) return false;
  if (elsewhereUntil(facts, "receipt", store).least > 0) return true;
  if ([...gaps.values()].includes(false) || !isNamed(facts)) return true;
  if (low !== undefined && duePlace(facts) <= sent) return low.since + pauseOf(low) < until;
  return (
    [...taken.values()].some(({ confirmed }) => confirmed === undefined) ||
    copies.some(
      ({ store: other, copy }) =>
        other === store && copy.seq > confirmedPlace && host.handled.has(copy.message_id)
    )
  );
}

/** @internal With no sign-in, call of the host, receipt or refusal open or owed, nothing is left that the end may wait for. The read of
 * another mailbox that the service refuses goes again with a regular heartbeat, which may come before the bound. */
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
        waitsFor(facts, "mail").some((wait) => waitUntil(wait) < ending.until) ||
        [...open.values()].some(({ request }) => request.verb === "mail")));
  return isBusy || isSigningIn(facts)
    ? []
    : ["end: the end of the list waits for something else than a sign-in that is out"];
}
