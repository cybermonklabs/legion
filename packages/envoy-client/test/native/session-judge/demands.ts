import { SESSION } from "./context";
import { deferralDemands } from "./deferral";
import { isNumberAhead, isReadingHeld, type ObservedCopy } from "./dropped";
import { endDemands } from "./ending";
import { type Facts, PUT_OFF_MS } from "./facts";
import type { Seen } from "./judge";
import { isUnread } from "./mailbox";
import { mayWait, overtakenDemands } from "./overtaken";
import { gapDemands } from "./page-gaps";
import { readingOf } from "./reading";
import { pauseOf, receiptDemands } from "./receipts";
import { restoredTopics, startOwed } from "./restoration";
import { silenceDemands } from "./standstill";
import { waitUntil } from "./waits";

/** @internal */
export const OMITTED = "calls: a new reading omits the highest dropped copy from reach";

/** @internal What a new reading has left out as reached is given at once, where nothing at the host holds it. */
export const claimDemands = (
  { claimed, putOff, taken }: Facts,
  { host }: Seen,
  hostCalls: number
): readonly string[] =>
  claimed === undefined || taken.has(claimed) || putOff.size > 0 || host.open.length >= hostCalls
    ? []
    : [OMITTED];

/** @internal The highest copy that the library got from this mailbox. A new reading
 * drops it, so its first read has to name it, unless an answered receipt has passed it. A page from before a lost list does not
 * count, since the library need not have taken it. */
export function highestDropped(facts: Facts): ObservedCopy | undefined {
  const { confirmedPlace, copies, invalidatedThrough, store: present } = facts;
  let last: ObservedCopy | undefined;
  for (const one of copies) {
    const { store, copy, call } = one;
    const isTaken = call === undefined || call > invalidatedThrough;
    if (store === present && isTaken && copy.seq > (last?.copy.seq ?? confirmedPlace)) last = one;
  }
  return last;
}

export function demandFaults(facts: Facts, seen: Seen): readonly string[] {
  const { host, now } = seen;
  if (facts.ending !== undefined) return endDemands(facts, host, now);
  const faults: string[] = [];
  const open = [...facts.open.values()];
  const paused = (key: string) => {
    const wait = facts.waits.get(key);
    return (
      facts.bad.has(key) ||
      (wait !== undefined && waitUntil(wait) > now) ||
      (key === "list" && mayWait(facts, now))
    );
  };
  if (
    facts.resolveAfter !== undefined &&
    facts.openAt !== undefined &&
    !paused("mail") &&
    !paused("page") &&
    !open.some(({ request }) => request.verb === "mail") &&
    facts.storedList?.rights === facts.rights
  )
    faults.push("calls: disagreeing first-page and live mailboxes have no fresh unnumbered read");
  const latest = facts.listObservations.at(-1);
  if (
    latest?.needsStart &&
    facts.question !== "open" &&
    facts.waitingList === undefined &&
    !paused("list") &&
    !open.some(({ request }) => request.verb === "list") &&
    restoredTopics(latest).length === 0
  )
    faults.push("follows: an owed sign-in waits for an unrelated save");
  const isOut = (verb: string) => open.some(({ request }) => request.verb === verb);
  faults.push(...silenceDemands(facts, now));
  if (
    facts.pageThrough !== undefined &&
    !facts.isElsewhere &&
    !paused("receipt") &&
    !isOut("receipt") &&
    !isReset(facts)
  )
    faults.push(...receiptDemands(facts, now), ...gapDemands(facts));
  faults.push(...overtakenDemands(facts, seen));
  if (startOwed(facts)) return faults;
  faults.push(...readDemands(facts, seen));
  if (
    facts.storedList?.rights === facts.rights &&
    facts.question !== "open" &&
    facts.waitingList === undefined &&
    !host.isAsked &&
    !paused("list") &&
    !isOut("list")
  )
    faults.push(...deferralDemands(facts, host, now));
  if (
    facts.slept.after !== undefined &&
    !paused("mail") &&
    !paused("page") &&
    now >= facts.refusedReads.at + pauseOf(facts.refusedReads) * 1.25 &&
    !isOut("mail")
  )
    faults.push("follows: no read follows the sign-in after a lost list");
  return faults;
}

/** @internal The pause of a put-off copy belongs to its mailbox. It holds no read of another one, and none that asks which one
 * stands. */
function readDemands(facts: Facts, { host, now }: Seen): readonly string[] {
  const { bad, doubts, open, refusedReads, rights, storedList, waits } = facts;
  const pauses = [waits.get("mail"), waits.get("page")];
  if (
    storedList?.rights !== rights ||
    bad.has("mail") ||
    pauses.some(
      (wait) => wait !== undefined && now < wait.at + (waitUntil(wait) - wait.at) * 1.25
    ) ||
    now < refusedReads.at + pauseOf(refusedReads) * 1.25 ||
    [...open.values()].some(({ request }) => request.verb === "mail")
  )
    return [];
  if (doubts.size > 0) return ["calls: no read asks at once which mailbox is the present one"];
  if (isUnread(facts)) return ["calls: no read of another mailbox goes at once"];
  const isPaused = [...facts.putOff.values()].some((at) => now < at + PUT_OFF_MS);
  return !isPaused && isReadingHeld(facts, host)
    ? ["calls: no read goes over a message that only a dropped copy has shown"]
    : [];
}

/** @internal A read without a number starts the reading anew, and no receipt goes until its page has come. */
const isReset = ({ open, store }: Facts): boolean =>
  [...open.values()].some(
    ({ request }) =>
      request.verb === "mail" &&
      (request.request.mailbox_id !== store || !request.request.after.has(SESSION))
  );

export function owedMail(facts: Facts, seen: Seen): readonly string[] {
  if (facts.store === "" || startOwed(facts)) return [];
  const waits = [facts.waits.get("mail"), facts.waits.get("page")];
  if (
    facts.bad.has("mail") ||
    waits.some((wait) => wait !== undefined && waitUntil(wait) > seen.now)
  )
    return [];
  const reading = readingOf(facts);
  const isUnread = facts.highestHeard > facts.reached;
  const owed = isUnread ? facts.highestHeard : (highestDropped(facts)?.copy.seq ?? 0n);
  if (reading === undefined || owed > reading.seq)
    return ["1: mail that the library heard of is not read before a heartbeat helps"];
  return isNumberAhead(facts)
    ? ["calls: no read follows a word on a number above the reading"]
    : [];
}
