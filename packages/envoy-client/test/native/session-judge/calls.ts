import { SESSION, sees } from "./context";
import { highestDropped, OMITTED } from "./demands";
import { holding, isReadAgain } from "./dropped";
import { endingFaults } from "./ending";
import { type Facts, momentOf, NONE, UNANSWERED_MS } from "./facts";
import { gapName } from "./host";
import type { Seen } from "./judge";
import { listFaults, replacesOlder } from "./lists";
import { isTooEarly, isTooLate, LATE } from "./overtaken";
import { spotOf } from "./page-place";
import { readingOf } from "./reading";
import { receiptSent } from "./receipts";
import { restoredTopics } from "./restoration";
import { begins } from "./standstill";
import { callKey, type SessionRequest } from "./types";
import { waitUntil } from "./waits";

/** @internal Judges a send from observations made before that send, then records the request. */
export function sentFacts(
  facts: Facts,
  call: number,
  request: SessionRequest,
  text: string,
  seen: Seen
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const { now, host, copies } = seen;
  const { verb } = request;
  const key = callKey(request);
  const ended = endingFaults(facts, request, now);
  if (verb === "list" && "end" in request.request)
    return { facts: { ...facts, newest: call, ending: ended.ending }, faults: ended.faults };
  const faults = [...ended.faults];
  const fail = (rule: string) => faults.push(`calls: ${rule} (${verb})`);
  if (
    verb !== "refuse" &&
    [...facts.open.values()].some(
      (one) => one.link === facts.link && one.request.verb === verb && now - one.at < UNANSWERED_MS
    )
  )
    fail("one_at_a_time");
  const waits = [facts.waits.get(key), verb === "mail" ? facts.waits.get("page") : undefined];
  if (waits.some((wait) => wait !== undefined && waitUntil(wait) > now)) fail("before_wait");
  if (facts.bad.has(key)) fail("after_bad_request");
  let next = facts;
  if (verb === "list") {
    faults.push(...listFaults(facts, request.request, host, now));
    if (isTooEarly(facts, now))
      faults.push("calls: a list that another program has overtaken again goes before its pause");
    if (isTooLate(facts, now)) faults.push(LATE);
    next = { ...next, overtaken: { ...next.overtaken, since: undefined } };
    if (!("end" in request.request)) {
      const list = request.request;
      if (list.start && facts.listObservations.some((one) => restoredTopics(one).length > 0))
        faults.push("follows: a restored topic's notice is not saved before the sign-in");
      if (facts.storedList === undefined && !list.start) fail("no_start");
      if (list.new_session && facts.storedList !== undefined) fail("new_session");
      if (
        list.start &&
        facts.storedList?.rights === facts.rights &&
        (facts.noList === undefined || facts.noList <= facts.storedList.call) &&
        (facts.startNeededAfter === undefined || facts.startNeededAfter < facts.storedList.call) &&
        (facts.mayStartAfter === undefined || facts.mayStartAfter < facts.storedList.call) &&
        (facts.logHeard === undefined || facts.logHeard === facts.storedList.list.log_id)
      )
        fail("unowed_start");
      if (
        list.whole &&
        (facts.noList === undefined || facts.noList <= (facts.storedList?.call ?? 0))
      )
        fail("whole");
      if (list.start) next = { ...replacesOlder(next), signIn: call };
      next = { ...next, trying: new Set([...next.trying, ...list.add]) };
      if (list.whole)
        next = {
          ...next,
          slept: { ...next.slept, isLost: true, after: undefined },
          invalidatedThrough: call,
          had: { ...next.had, since: call + 1 },
        };
    }
  }
  const reading = readingOf(facts);
  if (verb === "mail") {
    const { after, mailbox_id, reach } = request.request;
    const from = after.get(SESSION);
    const isAskedAnew =
      mailbox_id === undefined && (facts.doubts.size > 0 || facts.openAt !== undefined);
    if (isReadAgain(facts, request.request, text))
      faults.push("calls: a second read goes for one word on a number above the reading");
    const highest = highestDropped(facts);
    const dropped = highest?.copy.seq ?? 0n;
    const number = facts.had.store === facts.store ? facts.had.seq : reading?.seq;
    const reaches = (seq: bigint | undefined) =>
      facts.droppedThrough === 0 && seq !== undefined && seq >= dropped;
    if (
      from === undefined &&
      highest !== undefined &&
      !reaches(number) &&
      !isAskedAnew &&
      (mailbox_id !== facts.store || (reach ?? 0n) < dropped)
    ) {
      if (facts.page !== undefined && facts.page.call <= facts.otherLogAt && reaches(reading?.seq))
        next = { ...next, claimed: highest.copy.message_id };
      else faults.push(OMITTED);
    }
    if (from === undefined && mailbox_id === undefined && facts.resolveAfter !== undefined)
      next = { ...next, resolveAfter: undefined };
    if (from === undefined) next = { ...next, had: { ...NONE, since: call, last: facts.had.last } };
    else if (facts.had.store === mailbox_id && from < facts.had.seq)
      faults.push("calls: a read names a lower number than the last copy that the library got");
    if (
      from !== undefined &&
      (reading === undefined || mailbox_id !== facts.store || from > reading.seq)
    )
      fail("beyond_reading");
    if (
      reach !== undefined &&
      reach > 0n &&
      (mailbox_id !== facts.store ||
        (reach > facts.highestHeard &&
          reach > facts.resetReach &&
          (reach > facts.reached || reach <= (reading?.seq ?? -1n))))
    )
      fail("reach");
    if (facts.storedList?.rights !== facts.rights)
      faults.push("calls: a read goes before the list is stored under the present rights");
  }
  if (
    (verb === "receipt" || verb === "refuse") &&
    request.request.mailbox_id === seen.store &&
    (facts.pageThrough === undefined || facts.store !== request.request.mailbox_id)
  )
    fail("before_page");
  if (verb === "receipt") {
    const receipt = request.request;
    const result = receiptSent(facts, receipt, now);
    faults.push(...result.faults);
    next = { ...next, receipts: result.receipts };
    const place = receipt.places.get(SESSION);
    if (place !== undefined && receipt.mailbox_id === facts.store) {
      if (reading !== undefined && place.seq > reading.seq) fail("beyond_reading");
      const known = facts.copies.find(
        ({ store, copy }) => store === receipt.mailbox_id && copy.seq === place.seq
      );
      const at = known?.copy ?? (reading?.seq === place.seq ? reading : undefined);
      if (at !== undefined && (at.log_id !== place.log_id || at.log_seq !== place.log_seq))
        fail("place_number");
      if (!facts.spots.has(spotOf(receipt.mailbox_id, place)))
        faults.push("calls: a receipt names an entry that is no copy and that no page ended with");
      const unfinished = facts.copies.some(
        ({ store, copy }) =>
          store === receipt.mailbox_id &&
          copy.seq <= place.seq &&
          !host.handled.has(copy.message_id) &&
          !facts.settled.has(copy.message_id) &&
          (copies.some(
            (one) =>
              one.store === store && one.id === copy.message_id && sees(seen.level, one.project)
          ) ||
            host.open.some((one) => one.name === copy.message_id))
      );
      if (
        unfinished ||
        [...facts.refusing.values()].some(
          (one) => one.store === receipt.mailbox_id && one.seq <= place.seq
        )
      )
        fail("unfinished");
      if (holding(facts).some(({ isLoose, seq }) => !isLoose && seq <= place.seq))
        faults.push("receipts: a place passes a message that only a dropped copy has shown");
    }
    const handled = receipt.handled;
    if (handled !== null) {
      if (!host.handled.has(handled.message_id)) fail("handled");
      const known = facts.copies.filter(({ copy }) => copy.message_id === handled.message_id);
      if (
        known.length > 0 &&
        !known.some(
          ({ copy }) => copy.log_id === handled.log_id && copy.log_seq === handled.log_seq
        )
      )
        fail("handled_number");
      if (
        facts.copies.some(
          ({ store, copy, call: brought, signIn }) =>
            store === receipt.mailbox_id &&
            (brought === undefined || brought > signIn) &&
            facts.completed.has(copy.message_id) &&
            host.handled.has(copy.message_id) &&
            copy.log_id === handled.log_id &&
            copy.log_seq > handled.log_seq
        )
      )
        fail("handled_lower");
    }
    if (receipt.gaps.some((gap) => !host.gaps.has(gapName(gap)))) fail("gap_not_saved");
  }
  const last = facts.sent.get(key);
  if (
    last?.text === text &&
    last.causes === facts.causes &&
    last.progress === facts.progress &&
    now - last.at < UNANSWERED_MS
  )
    faults.push(`6: the same ${verb} goes again without a pause, a step forward or a cause`);
  const burst = { at: now, calls: facts.burst.at === now ? facts.burst.calls + 1 : 1 };
  if (burst.calls > 100) faults.push("6: calls go round without a pause");
  const target =
    request.verb === "refuse"
      ? copies.find(
          ({ store, seq }) => store === request.request.mailbox_id && seq === request.request.seq
        )?.id
      : undefined;
  const asked = {
    request,
    id: call.toString(16).padStart(32, "0"),
    at: now,
    link: facts.link,
    store: facts.store,
    target,
    moment: momentOf(facts),
    wishes: new Set(verb === "list" ? host.changes.map(({ id }) => id) : []),
    shown: undefined,
    again: new Set<string>(),
  };
  return {
    facts: {
      ...next,
      burst,
      newest: call,
      stands: begins(facts.stands, key, now),
      open: new Map(facts.open).set(call, asked),
      sent: new Map(facts.sent).set(key, {
        request: request.request,
        text,
        at: now,
        causes: facts.causes,
        progress: facts.progress,
      }),
      refusing:
        request.verb === "refuse"
          ? new Map(facts.refusing).set(key, {
              store: request.request.mailbox_id,
              seq: request.request.seq,
            })
          : facts.refusing,
    },
    faults,
  };
}
