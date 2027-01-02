import { isToldByList } from "./answer-gaps";
import { confirmingFaults } from "./confirming";
import { SESSION, sees } from "./context";
import { holdingSurely } from "./dropped";
import { elsewhereFaults, sentElsewhere } from "./elsewhere";
import { endingFaults } from "./ending";
import { isLastTry } from "./ending-owed";
import { type Asked, type Facts, UNANSWERED_MS, UNREAD } from "./facts";
import { isForFull } from "./full-page";
import { gapName } from "./host";
import type { Seen } from "./judge";
import { burstFaults, burstWith } from "./list-burst";
import { listFaults, replacesOlder } from "./lists";
import { momentOf } from "./nothing";
import { pauseFaults, sentRow } from "./overtaken";
import { spotOf } from "./page-place";
import { readSent } from "./read-sent";
import { readingOf } from "./reading";
import { pauseOf, receiptSent } from "./receipts";
import { refuseFaults } from "./refuse-sent";
import { restoredTopics } from "./restoration";
import { begins } from "./standstill";
import { callKey, type SessionRequest } from "./types";
import { surelyWaits, waitsOfCall, waitUntil } from "./waits";

/** @internal The library slows a kind of call down after 64 whose answers settle nothing, so a round has to show before that. */
const MOST_AT_ONCE = 40;

const goesFreed = (facts: Facts, key: string): Facts => ({
  ...facts,
  bad: new Map([...facts.bad].filter(([other]) => other !== key)),
  freed: new Set([...facts.freed].filter((other) => other !== key)),
});

/** @internal Judges a send from observations made before that send, then records the request. One read goes at once after the sign-in of
 * a recovery, so an answer without use to a read from before that recovery begins no pause for it. A sign-in in the place of a list that
 * the service calls malformed can go at once or after the pause of that list. */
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
  const ended = endingFaults(facts, request, host, now);
  if (verb === "list" && "end" in request.request)
    return { facts: { ...facts, newest: call, ending: ended.ending }, faults: ended.faults };
  const faults = [...ended.faults];
  const fail = (rule: string) => faults.push(`calls: ${rule} (${verb})`);
  if (
    verb !== "refuse" &&
    [...facts.open].some(
      ([id, one]) =>
        one.link === facts.link &&
        one.request.verb === verb &&
        now - one.at < UNANSWERED_MS &&
        !(
          one.id === UNREAD &&
          (verb === "list" ||
            id <= facts.movedAt ||
            one.mayGoAgain === true ||
            (verb === "receipt" && isLastTry(facts, key, now)) ||
            (verb === "mail" && id <= Math.max(facts.invalidatedThrough, ...facts.doubts.values())))
        )
    )
  )
    fail("one_at_a_time");
  const target =
    request.verb === "refuse"
      ? [
          ...facts.copies.map(({ copy: { message_id: id, seq }, store }) => ({ id, seq, store })),
          ...copies,
        ].find(
          ({ store, seq }) => store === request.request.mailbox_id && seq === request.request.seq
        )?.id
      : undefined;
  const waits = verb === "mail" ? surelyWaits(facts) : waitsOfCall(facts, key, target);
  if (waits.some((wait) => waitUntil(wait) > now)) fail("before_wait");
  if (facts.bad.has(key) && !facts.freed.has(key)) fail("after_bad_request");
  faults.push(...elsewhereFaults(facts, request, now));
  let next = sentElsewhere(facts.freed.has(key) ? goesFreed(facts, key) : facts, request);
  if (verb === "list") {
    faults.push(...listFaults(facts, request.request, host, now));
    faults.push(...pauseFaults(facts, request.request, { host, now }));
    next = { ...next, overtaken: sentRow(next.overtaken, request.request, now) };
    if (!("end" in request.request)) {
      const list = request.request;
      faults.push(...confirmingFaults(facts, list, now));
      if (list.start && facts.listObservations.some((one) => restoredTopics(one).length > 0))
        faults.push("follows: a restored topic's notice is not saved before the sign-in");
      if (facts.listObservations.some((one) => one.saysKnown && !one.wasSaved))
        faults.push("follows: a list goes out before the host has saved that the service knew one");
      if (facts.storedList === undefined && !list.start) fail("no_start");
      if (list.new_session && facts.storedList !== undefined) fail("new_session");
      if (
        list.start &&
        facts.storedList?.rights === facts.rights &&
        (facts.noList === undefined || facts.noList <= facts.storedList.call) &&
        (facts.startNeededAfter === undefined || facts.startNeededAfter < facts.storedList.call) &&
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
    const { at, least, link } = facts.refusedReads;
    if (link === facts.link && now < at + pauseOf({ tries: least - 1 }))
      faults.push("calls: a read that has found no list twice goes again before its pause");
    const read = readSent(facts, call, request.request, text, host, now);
    faults.push(...read.faults);
    next = { ...next, ...read.facts };
  }
  if (
    (verb === "receipt" || verb === "refuse") &&
    request.request.mailbox_id === seen.store &&
    (facts.pageThrough === undefined || facts.store !== request.request.mailbox_id) &&
    !(request.verb === "receipt" && isForFull(facts, request.request))
  )
    fail("before_page");
  if (request.verb === "refuse") faults.push(...refuseFaults(facts, request.request, target));
  if (verb === "receipt") {
    const receipt = request.request;
    if (!isForFull(facts, receipt)) {
      const result = receiptSent(facts, receipt, now, isLastTry(facts, key, now));
      faults.push(...result.faults);
      next = { ...next, receipts: result.receipts };
    }
    next = {
      ...next,
      namedGaps: new Set([...facts.namedGaps, ...receipt.gaps.map(gapName)]),
    };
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
      if (holdingSurely(facts).some(({ seq }) => seq <= place.seq))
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
    if (receipt.gaps.some((gap) => isToldByList(facts, gapName(gap))))
      faults.push("receipts: a receipt names a gap before the list that brought it is saved");
  }
  const last = facts.sent.get(key);
  if (
    last?.text === text &&
    last.causes === facts.causes &&
    last.progress === facts.progress &&
    now - last.at < UNANSWERED_MS &&
    !((verb === "receipt" || verb === "refuse") && isLastTry(facts, key, now))
  )
    faults.push(`6: the same ${verb} goes again without a pause, a step forward or a cause`);
  const change =
    request.verb === "list" && !("end" in request.request) ? request.request : undefined;
  const burst = burstWith(facts, change, now);
  faults.push(...burstFaults(burst));
  if (burst.calls > MOST_AT_ONCE) faults.push("6: calls go round without a pause");
  const isOlder = ([id, one]: readonly [number, Asked]): readonly [number, Asked] => {
    const isSame =
      callKey(one.request) === key ||
      (verb === "refuse" && one.request.verb === verb && one.target === target);
    return [id, isSame ? { ...one, isRepeated: true } : one];
  };
  const asked = {
    request,
    id: call.toString(16).padStart(32, "0"),
    at: now,
    link: facts.link,
    rights: facts.rights,
    store: facts.store,
    target,
    moment: momentOf(facts),
    wishes: new Set(verb === "list" ? host.changes.map(({ id }) => id) : []),
    shown: undefined,
    need: Math.max(facts.startNeededAfter ?? 0, facts.noList ?? 0),
    isRepeated: false,
    again: new Set<string>(),
  };
  return {
    facts: {
      ...next,
      burst,
      newest: call,
      stands: begins(facts.stands, key, now),
      open: new Map([...facts.open].map(isOlder)).set(call, asked),
      newestRead: request.verb === "mail" ? call : facts.newestRead,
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
              id: target,
            })
          : facts.refusing,
    },
    faults,
  };
}
