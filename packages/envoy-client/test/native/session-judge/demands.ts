import { type Facts, readingOf, waitUntil } from "./facts";
import type { Seen } from "./judge";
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

export function demandFaults(facts: Facts, { now }: Seen): readonly string[] {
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
    !paused("list") &&
    !open.some(({ request }) => request.verb === "list") &&
    restoredTopics(latest).length === 0
  )
    faults.push("follows: an owed sign-in waits for an unrelated save");
  return faults;
}

export function owedMail(facts: Facts, now: number): readonly string[] {
  if (facts.store === "" || startOwed(facts)) return [];
  const wait = facts.waits.get("mail") ?? facts.waits.get("page");
  if (facts.bad.has("mail") || (wait !== undefined && waitUntil(wait) > now)) return [];
  const reading = readingOf(facts);
  return reading === undefined || facts.highestHeard > reading.seq
    ? ["1: mail that the library heard of is not read before a heartbeat helps"]
    : [];
}
