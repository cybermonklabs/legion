import { SESSION } from "./context";
import { elsewhereUntil, LONGEST_PART } from "./elsewhere";
import type { Asked, Facts } from "./facts";
import { gapName, type Host } from "./host";
import { isUnread } from "./mailbox";
import { duePlace, pauseOf } from "./receipts";
import { startOwed } from "./restoration";
import { callKey, type SessionRequest } from "./types";
import { longestUntil, waitsFor, waitUntil } from "./waits";

/** @internal The host has ended the session for good: when it said so, and by when its bound is over. `isOut` is true once the
 * end of the list has gone out, or the end of the presence where no list can be named. */
export interface Ending {
  readonly at: number;
  readonly until: number;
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
  return (
    (handled !== null && !facts.namedDone.has(handled.message_id)) ||
    gaps.some((gap) => facts.gaps.get(gapName(gap)) === false) ||
    [...facts.taken].some(
      ([id, { confirmed, seq, store }]) =>
        store === request.request.mailbox_id &&
        confirmed === undefined &&
        seq <= counts &&
        facts.completed.has(id)
    )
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
  const isTooLate =
    low !== undefined && low.at + pauseOf({ tries: low.most }) * LONGEST_PART >= until;
  if (pageThrough !== undefined)
    return duePlace(facts) > (isTooLate && sent > confirmedPlace ? sent : confirmedPlace);
  return (
    !startOwed(facts) &&
    [...taken].some(([id, { confirmed }]) => confirmed === undefined && completed.has(id))
  );
}

export function endingFaults(
  facts: Facts,
  request: SessionRequest,
  now: number
): { readonly ending: Ending | undefined; readonly faults: readonly string[] } {
  const { ending, newestListId } = facts;
  if (ending === undefined) return { ending, faults: [] };
  if (request.verb !== "list")
    return {
      ending,
      faults: ending.isOut ? ["end: another call goes out after the end of the session"] : [],
    };
  if (!("end" in request.request))
    return { ending, faults: ["end: a list goes out after the host has ended the session"] };
  const faults: string[] = [];
  if (request.request.list_id !== newestListId)
    faults.push("end: the end names another list than the newest that an answer has named");
  const isEarly = !ending.isOut && now < (ending.at + ending.until) / 2;
  if (isEarly && isSigningIn(facts, ending.heard))
    faults.push("end: the end goes out before the answer to a sign-in that is out");
  if (isEarly && hasReceiptLeft(facts, ending.until))
    faults.push("end: the end goes out before a receipt or a refusal that can still go");
  return { ending: { ...ending, isOut: true }, faults };
}

/** @internal The presence ends beside the end of the list, or alone where no answer has named a list. */
export function presenceEnds({ ending, newestListId }: Facts): Ending | undefined {
  return ending === undefined || newestListId !== undefined ? ending : { ...ending, isOut: true };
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
 * sign-in is owed none comes. One that waits can go only if its pause ends within the bound. What a receipt said that has heard of
 * another mailbox is still to be said. */
function owesReceipt(facts: Facts, host: Host, until: number): boolean {
  const { confirmedPlace, copies, gaps, pageThrough, store, taken } = facts;
  const { low, sent } = facts.receipts;
  if (pageThrough === undefined && startOwed(facts)) return false;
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

/** @internal With no sign-in, call of the host, receipt or refusal open or owed, nothing is left that the end may wait for. */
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
      (waitsFor(facts, "mail").some((wait) => waitUntil(wait) < ending.until) ||
        [...open.values()].some(({ request }) => request.verb === "mail")));
  return isBusy || isSigningIn(facts)
    ? []
    : ["end: the end of the list waits for something else than a sign-in that is out"];
}
