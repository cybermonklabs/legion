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
 * lets the next list go at once. `isFree` says that at the last rest only this pause held the list. */
export interface Overtaken {
  readonly tries: number;
  readonly since: number | undefined;
  readonly link: number;
  readonly isFree: boolean;
}

/** @internal The first retry goes at once, and each later one waits longer. */
const pauseOf = ({ tries }: Overtaken): number =>
  tries < 2 ? 0 : (PAUSES_MS[Math.min(tries - 1, PAUSES_MS.length) - 1] ?? 0);

const waits = ({ link, overtaken }: Facts, now: number, share: number): boolean =>
  overtaken.since !== undefined &&
  overtaken.link === link &&
  now < overtaken.since + pauseOf(overtaken) * share;

export const isTooEarly = (facts: Facts, now: number): boolean => waits(facts, now, 1);

export const mayWait = (facts: Facts, now: number): boolean => waits(facts, now, MOST_LATE);

export const isTooLate = (facts: Facts, now: number): boolean =>
  facts.overtaken.isFree &&
  facts.overtaken.link === facts.link &&
  facts.overtaken.since !== undefined &&
  !mayWait(facts, now);

function isFree(facts: Facts, { host, now }: Seen): boolean {
  const { bad, deferred, listObservations, open, overtaken, question, refusals, waitingList } =
    facts;
  const wait = facts.waits.get("list");
  const isWished = host.changes.some(
    ({ id, topic }) => !refusals.settled.has(id) && (deferred.get(topic) ?? 0) <= now
  );
  return (
    overtaken.tries > 1 &&
    overtaken.link === facts.link &&
    question !== "open" &&
    waitingList === undefined &&
    !host.isAsked &&
    !bad.has("list") &&
    (wait === undefined || waitUntil(wait) <= now) &&
    ![...open.values()].some(({ request }) => request.verb === "list") &&
    !listObservations.some((one) => restoredTopics(one).length > 0) &&
    (startOwed(facts) || isWished)
  );
}

const hasListToSend = (facts: Facts, { host }: Pick<Seen, "host">): boolean =>
  startOwed(facts) ||
  host.isAsked ||
  host.changes.length > 0 ||
  facts.listObservations.some(({ wasSaved }) => !wasSaved);

/** @internal A moment in which no list is wanted ends the row, once the host has saved the last answer. */
export const restsFrom = (facts: Facts, seen: Seen): Facts =>
  facts.overtaken.tries === 0 || hasListToSend(facts, seen)
    ? { ...facts, overtaken: { ...facts.overtaken, isFree: isFree(facts, seen) } }
    : { ...facts, overtaken: { ...facts.overtaken, tries: 0, since: undefined, isFree: false } };

export const overtakenDemands = (facts: Facts, seen: Seen): readonly string[] =>
  facts.overtaken.since !== undefined && !mayWait(facts, seen.now) && isFree(facts, seen)
    ? [LATE]
    : [];
