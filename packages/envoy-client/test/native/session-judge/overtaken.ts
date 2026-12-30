import type { Facts } from "./facts";
import type { Seen } from "./judge";
import { restoredTopics, startOwed } from "./restoration";
import { waitUntil } from "./waits";

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];
const MOST_LATE = 1.25;

/** @internal */
export const LATE =
  "calls: a list that another program has overtaken again goes later than its pause";

/** @internal How many answers `changed` in a row the list has heard, and since when it waits for the last of them. A new connection
 * lets the next list go at once. `least` counts from the last moment in which no list was wanted. One in which the host is asked,
 * or in which a save that waits brings something to send, may end the row or not. `isFree` says that at the last rest only this pause held the list. */
export interface Overtaken {
  readonly tries: number;
  readonly least: number;
  readonly since: number | undefined;
  readonly link: number;
  readonly isFree: boolean;
}

/** @internal The first retry goes at once, and each later one waits longer. */
const pauseOf = (tries: number): number =>
  tries < 2 ? 0 : (PAUSES_MS[Math.min(tries - 1, PAUSES_MS.length) - 1] ?? 0);

const waits = ({ link, overtaken }: Facts, now: number, ms: number): boolean =>
  overtaken.since !== undefined && overtaken.link === link && now < overtaken.since + ms;

export const isTooEarly = (facts: Facts, now: number): boolean =>
  waits(facts, now, pauseOf(facts.overtaken.least));

export const mayWait = (facts: Facts, now: number): boolean =>
  waits(facts, now, pauseOf(facts.overtaken.tries) * MOST_LATE);

export const isTooLate = (facts: Facts, now: number): boolean =>
  facts.overtaken.isFree &&
  facts.overtaken.link === facts.link &&
  facts.overtaken.since !== undefined &&
  !mayWait(facts, now);

function isFree(facts: Facts, { host, now }: Seen): boolean {
  const { bad, deferred, listObservations, overtaken, question, refusals, waitingList } = facts;
  const wait = facts.waits.get("list");
  const isWished = host.changes.some(
    ({ id, topic }) => !refusals.settled.has(id) && (deferred.get(topic)?.until ?? 0) <= now
  );
  return (
    overtaken.tries > 1 &&
    overtaken.link === facts.link &&
    question !== "open" &&
    waitingList === undefined &&
    !host.isAsked &&
    !bad.has("list") &&
    (wait === undefined || waitUntil(wait) <= now) &&
    !isListOut(facts) &&
    !listObservations.some((one) => restoredTopics(one).length > 0) &&
    (startOwed(facts) || isWished)
  );
}

const isListOut = ({ open }: Facts): boolean =>
  [...open.values()].some(({ request }) => request.verb === "list");

/** @internal A change that an answer has refused never goes out again, though the host still has to save that. */
const hasListToSend = (facts: Facts, { host }: Pick<Seen, "host">): boolean =>
  startOwed(facts) ||
  facts.slept.isLost ||
  host.changes.some(({ id }) => !facts.refusals.settled.has(id)) ||
  isListOut(facts) ||
  [...facts.removals.words.values()].some(({ isOwed }) => isOwed);

const isHeldBack = ({ listObservations, question, removals, waitingList }: Facts): boolean =>
  question === "open" ||
  waitingList !== undefined ||
  removals.due.length > 0 ||
  listObservations.some((one) => restoredTopics(one).length > 0);

/** @internal An answer after which nothing is left to send, but for what a save still has to bring, may end the row, however soon that
 * save comes. */
export function mayEndRow(facts: Facts, seen: Pick<Seen, "host">): Facts {
  const { overtaken } = facts;
  return overtaken.least === 0 || hasListToSend(facts, seen)
    ? facts
    : { ...facts, overtaken: { ...overtaken, least: 0 } };
}

/** @internal A moment in which no list is wanted ends the row. */
export function restsFrom(facts: Facts, seen: Seen): Facts {
  const { overtaken } = facts;
  if (overtaken.tries === 0 || hasListToSend(facts, seen))
    return { ...facts, overtaken: { ...overtaken, isFree: isFree(facts, seen) } };
  return {
    ...facts,
    overtaken: isHeldBack(facts)
      ? { ...overtaken, least: 0, isFree: false }
      : { ...overtaken, tries: 0, least: 0, since: undefined, isFree: false },
  };
}

export const overtakenDemands = (facts: Facts, seen: Seen): readonly string[] =>
  facts.overtaken.since !== undefined && !mayWait(facts, seen.now) && isFree(facts, seen)
    ? [LATE]
    : [];
