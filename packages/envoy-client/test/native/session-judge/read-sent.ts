import type { SessionMailRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import { highestDropped, OMITTED } from "./demands";
import { highestMissed, isReadAgain } from "./dropped";
import { elsewhereUntil } from "./elsewhere";
import type { Facts } from "./facts";
import type { Host } from "./host";
import { NONE } from "./nothing";
import { readingOf } from "./reading";

/** @internal The host has got this message from this mailbox on this connection. A copy under a second number is not given again, and
 * the library takes that number all the same. */
const isGiven = ({ link, store, taken }: Facts, id: string): boolean =>
  taken.get(id)?.link === link && taken.get(id)?.store === store;

/** @internal Judges the numbers that a read names, and gives what it changes. The next try of a read from the start begins no other
 * reading: the page of either sets the number. */
export function readSent(
  facts: Facts,
  call: number,
  request: Omit<SessionMailRequest, "request_id">,
  text: string,
  host: Host,
  now: number
): { readonly facts: Partial<Facts>; readonly faults: readonly string[] } {
  const faults: string[] = [];
  const reading = readingOf(facts);
  let next: Partial<Facts> = {};
  const { after, mailbox_id, reach } = request;
  const from = after.get(SESSION);
  const isFirstInPause =
    facts.pageThrough === undefined && now < elsewhereUntil(facts, "mail", facts.store).most;
  const isAskedAnew =
    mailbox_id === undefined &&
    (facts.doubts.size > 0 || facts.openAt !== undefined || isFirstInPause);
  if (!isAskedAnew && isReadAgain(facts, request, text))
    faults.push("calls: a second read goes for one word on a number above the reading");
  const highest = highestDropped(facts);
  const dropped = highest?.copy.seq ?? 0n;
  const number = facts.had.store === facts.store ? facts.had.seq : reading?.seq;
  const isKnown =
    highest !== undefined &&
    ([facts.completed, facts.settled].some((done) => done.has(highest.copy.message_id)) ||
      host.open.some(({ name }) => name === highest.copy.message_id) ||
      isGiven(facts, highest.copy.message_id) ||
      [...facts.refusing.values()].some(
        ({ store, seq }) => store === facts.store && seq === highest.copy.seq
      ));
  const reaches = (seq: bigint | undefined) =>
    facts.droppedThrough === 0 && seq !== undefined && seq >= dropped;
  if (
    from === undefined &&
    highest !== undefined &&
    !reaches(isKnown ? reading?.seq : number) &&
    !isAskedAnew &&
    (mailbox_id !== facts.store || (reach ?? 0n) < dropped)
  ) {
    if (facts.page !== undefined && facts.page.call <= facts.otherLogAt && reaches(reading?.seq))
      next = { ...next, claimed: highest.copy.message_id };
    else faults.push(OMITTED);
  }
  const missed = highestMissed(facts, host);
  if (
    from === undefined &&
    !isAskedAnew &&
    missed > 0n &&
    (mailbox_id !== facts.store || (reach ?? 0n) < missed)
  )
    faults.push("calls: the read for a dropped copy does not name its number as reach");
  if (
    mailbox_id === undefined &&
    !isAskedAnew &&
    facts.pageThrough !== undefined &&
    facts.resolveAfter === undefined &&
    ![...facts.dropped.values()].some(({ isAway, store }) => isAway && store === facts.store)
  )
    faults.push("calls: a read asks which mailbox stands, and no other one has been named");
  next = { ...next, hasRead: true };
  if (from === undefined && mailbox_id === undefined && facts.resolveAfter !== undefined)
    next = { ...next, resolveAfter: undefined };
  const isAgain = [...facts.open].some(
    ([id, { link, request: one }]) =>
      link === facts.link &&
      one.verb === "mail" &&
      !one.request.after.has(SESSION) &&
      id >= Math.max(facts.had.since, facts.droppedThrough)
  );
  if (from === undefined && !isAgain)
    next = { ...next, had: { ...NONE, since: call, last: facts.had.last } };
  if (from !== undefined && facts.had.store === mailbox_id && from < facts.had.seq)
    faults.push("calls: a read names a lower number than the last copy that the library got");
  if (
    from !== undefined &&
    (reading === undefined || mailbox_id !== facts.store || from > reading.seq)
  )
    faults.push("calls: beyond_reading (mail)");
  if (
    reach !== undefined &&
    reach > 0n &&
    (mailbox_id !== facts.store ||
      (reach > facts.highestHeard &&
        reach > facts.resetReach &&
        reach > (facts.heardBefore.get(facts.store) ?? 0n) &&
        (reach > facts.reached || reach <= (number ?? -1n))))
  )
    faults.push("calls: reach (mail)");
  if (facts.storedList?.rights !== facts.rights)
    faults.push("calls: a read goes before the list is stored under the present rights");
  return { facts: next, faults };
}
