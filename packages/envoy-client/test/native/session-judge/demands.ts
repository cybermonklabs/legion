import { type Facts, readingOf, waitUntil } from "./facts";
import type { Seen } from "./judge";
import { SESSION } from "./context";
import { endDemands } from "./ending";
import { pauseOf, receiptDemands } from "./receipts";
import { restoredTopics, startOwed } from "./restoration";

/** @internal The highest copy that the library got from this mailbox and that no receipt has settled. A new reading drops it,
 * so its first read has to name it. A page from before a lost list does not count, since the library need not have taken it. */
export function droppedReach(facts: Facts, { host }: Seen): bigint {
  let last = 0n;
  for (const { store, copy, call } of facts.copies) {
    const isTaken = call === undefined || call > facts.invalidatedThrough;
    const isSettled =
      copy.seq <= facts.confirmedPlace &&
      (host.handled.has(copy.message_id) || facts.settled.has(copy.message_id));
    if (store === facts.store && isTaken && !isSettled && copy.seq > last) last = copy.seq;
  }
  return last;
}

export function demandFaults(
  facts: Facts,
  { host, now }: Seen,
  hostCalls: number
): readonly string[] {
  if (facts.ending !== undefined) return endDemands(facts, host, now);
  const faults: string[] = [];
  const open = [...facts.open.values()];
  const paused = (key: string) => {
    const wait = facts.waits.get(key);
    return facts.bad.has(key) || (wait !== undefined && waitUntil(wait) > now);
  };
  if (
    facts.resolveAfter !== undefined &&
    !paused("mail") &&
    !open.some(({ request }) => request.verb === "mail") &&
    facts.storedList?.rights === facts.rights
  )
    faults.push("calls: disagreeing first-page and live mailboxes have no fresh unnumbered read");
  const latest = facts.listObservations.at(-1);
  if (
    latest !== undefined &&
    latest.needsStart &&
    facts.question !== "open" &&
    facts.waitingList === undefined &&
    !paused("list") &&
    !open.some(({ request }) => request.verb === "list") &&
    restoredTopics(latest).length === 0
  )
    faults.push("follows: an owed sign-in waits for an unrelated save");
  const isOut = (verb: string) => open.some(({ request }) => request.verb === verb);
  if (startOwed(facts)) return faults;
  if (facts.pageThrough !== undefined && !paused("receipt") && !isOut("receipt") && !isReset(facts))
    faults.push(...receiptDemands(facts, now));
  if (
    facts.slept.after !== undefined &&
    !paused("mail") &&
    !paused("page") &&
    now >= facts.refusedReads.at + pauseOf(facts.refusedReads) * 1.25 &&
    !isOut("mail") &&
    host.open.length < hostCalls &&
    facts.putOff.size === 0
  )
    faults.push("follows: no read follows the sign-in after a lost list");
  return faults;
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
  const wait = facts.waits.get("mail") ?? facts.waits.get("page");
  if (facts.bad.has("mail") || (wait !== undefined && waitUntil(wait) > seen.now)) return [];
  const reading = readingOf(facts);
  const isUnread = facts.highestHeard > facts.reached;
  const owed = isUnread ? facts.highestHeard : droppedReach(facts, seen);
  return reading === undefined || owed > reading.seq
    ? ["1: mail that the library heard of is not read before a heartbeat helps"]
    : [];
}
