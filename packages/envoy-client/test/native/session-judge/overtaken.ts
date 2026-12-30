import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Seen } from "./judge";
import { restoredTopics, startOwed } from "./restoration";
import type { ListRequest } from "./types";
import { waitUntil } from "./waits";

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];
const MOST_LATE = 1.25;

/** @internal */
export const LATE =
  "calls: a list that another program has overtaken again goes later than its pause";

/** @internal How many answers `changed` in a row the list has heard, and since when it waits for the last of them. A new connection
 * ends none of these pauses. `least` counts from the last moment in which no list was wanted. One in which the host is asked,
 * or in which a save that waits brings something to send, may end the row or not. `isFree` says that at the last rest only this pause held the list. */
export interface Overtaken {
  readonly tries: number;
  readonly least: number;
  readonly since: number | undefined;
  readonly isFree: boolean;
}

/** @internal The first retry goes at once, and each later one waits longer. */
const pauseOf = (tries: number): number =>
  tries < 2 ? 0 : (PAUSES_MS[Math.min(tries - 1, PAUSES_MS.length) - 1] ?? 0);

const waits = ({ overtaken }: Facts, now: number, ms: number): boolean =>
  overtaken.since !== undefined && now < overtaken.since + ms;

export const isTooEarly = (facts: Facts, now: number): boolean =>
  waits(facts, now, pauseOf(facts.overtaken.least));

export const mayWait = (facts: Facts, now: number): boolean =>
  waits(facts, now, pauseOf(facts.overtaken.tries) * MOST_LATE);

export const isTooLate = (facts: Facts, now: number): boolean =>
  facts.overtaken.isFree && facts.overtaken.since !== undefined && !mayWait(facts, now);

function isFree(facts: Facts, { host, now }: Seen): boolean {
  const { bad, deferred, listObservations, overtaken, question, refusals, waitingList } = facts;
  const wait = facts.waits.get("list");
  const isWished = host.changes.some(
    ({ id, topic }) => !refusals.settled.has(id) && (deferred.get(topic)?.until ?? 0) <= now
  );
  return (
    overtaken.tries > 1 &&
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

/** @internal After this answer to a list. Only a `stored` that has carried a change ends the row, or one after which none is left: a
 * sign-in between two tries begins no pauses anew. A whole list names what waits as well, so it may count as such. */
export function rowAfter(
  { overtaken, refusals }: Facts,
  { add, remove, whole }: Exclude<ListRequest, { readonly end: true }>,
  status: SessionListResult["status"],
  { host, now }: Pick<Seen, "host" | "now">
): Overtaken {
  const { least, tries } = overtaken;
  if (status === "changed")
    return { tries: tries + 1, least: least + 1, since: now, isFree: false };
  const row = { ...overtaken, since: undefined, isFree: false };
  if (status !== "stored") return row;
  const isWaiting = host.changes.some(({ id }) => !refusals.settled.has(id));
  if (isWaiting && whole) return { ...row, least: 0 };
  return isWaiting && add.length + remove.length === 0 ? row : { ...row, tries: 0, least: 0 };
}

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
