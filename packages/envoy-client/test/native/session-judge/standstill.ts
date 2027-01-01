import { SESSION } from "./context";
import { isDeferred } from "./deferral";
import { holdingSurely, isReadingHeld } from "./dropped";
import type { Facts } from "./facts";
import { gapName, type Host } from "./host";
import type { Seen } from "./judge";
import { duePlace, ownPlace } from "./receipts";
import { startOwed } from "./restoration";
import { callKey, type SessionAnswer } from "./types";
import { isPageOpen } from "./waits";

const STILL_MS = 2 * 60_000;

/** @internal Since when each kind of call, the heartbeat and each call of the host has had no answer that counts. */
export type Stands = ReadonlyMap<string, number>;

export const hostCall = (name: string): string => `host ${name}`;

/** @internal A connection owes a read, and without one no read can go, so the reads stand still from the end of the connection
 * before or, without that, from this one on. */
export const CONNECTION = "connection";

const isReadOwed = (facts: Facts): boolean =>
  isPageOpen(facts) || facts.pageThrough === undefined || hasMoreToRead(facts);

/** @internal More is known than a page has shown, or the last page has said that more is to come. A wait that a page names says neither. */
const hasMoreToRead = ({ fullOn, highestHeard, page, reached, slept }: Facts): boolean =>
  fullOn !== undefined ||
  page?.page.more === true ||
  highestHeard > reached ||
  slept.isLost ||
  slept.after !== undefined;

/** @internal A call goes out. Where an earlier one of its kind still waits, the standstill has begun with that one. */
export const begins = (stands: Stands, key: string, now: number): Stands =>
  stands.has(key) ? stands : new Map(stands).set(key, now);

/** @internal The standstill is over, and where a later try is still out the next one begins now. */
export function moves(stands: Stands, key: string, isOut: boolean, now: number): Stands {
  const over = key === "mail" ? [key, CONNECTION] : [key];
  const rest = new Map([...stands].filter(([other]) => !over.includes(other)));
  return isOut ? rest.set(key, now) : rest;
}

function brings(
  before: Facts,
  after: Facts,
  call: number,
  answer: SessionAnswer
): "yes" | "perhaps" | "no" {
  if ("refusal" in answer) return "no";
  const isFull = "gaps_full" in answer.result && answer.result.gaps_full === true;
  const own = after.page?.call === call ? after.page.page : undefined;
  const page = isFull && "copies" in answer.result ? answer.result : own;
  const known = page?.copies.map(({ message_id }) => before.taken.get(message_id)) ?? [];
  const hasNewGap = page?.gaps.some((gap) => {
    const name = gapName(gap);
    return !before.gaps.has(name) && !before.broughtGaps.has(name);
  });
  const isAtEnd = after.pageThrough !== undefined && !hasMoreToRead(after);
  if (known.includes(undefined) || isAtEnd) return "yes";
  const isFurther = after.reached > before.reached;
  const isBack =
    after.store !== before.store && after.reached <= (after.heardBefore.get(after.store) ?? -1n);
  const asked = before.open.get(call)?.request;
  const from = asked?.verb === "mail" ? asked.request.after.get(SESSION) : undefined;
  const isFromStart = asked?.verb === "mail" && from === undefined;
  const isRisen = from !== undefined && (own?.through.get(SESSION)?.seq ?? 0n) > from;
  if (isFurther && !isBack && !isFromStart) return "yes";
  const mayBeNew = known.some((one) => one?.confirmed === "over" || one?.mayBeNew);
  return isFurther || isRisen || hasNewGap || mayBeNew ? "perhaps" : "no";
}

/** @internal Any answer but "try again" moves the calls of its own kind, and those alone, but for one to a list that a
 * sign-in has replaced. Reads move only with their mail. Where a page names a wait and more is to be read, the next standstill
 * begins with that page. */
export function movedBy(
  before: Facts,
  after: Facts,
  call: number,
  answer: SessionAnswer,
  now: number
): Facts {
  const asked = before.open.get(call);
  if (asked === undefined || after.open.has(call)) return after;
  const key = callKey(asked.request);
  if (key === "list" && call <= before.listResetThrough) return after;
  const isPutOff =
    "refusal" in answer && (answer.refusal.code === "unavailable" || after.bad.has(key));
  if (isPutOff) return after;
  const mail = key === "mail" ? brings(before, after, call, answer) : "yes";
  if (mail === "no") return after;
  const isOut =
    (key !== "mail" || isReadOwed(after)) &&
    [...after.open].some(([other, { request }]) => other > call && callKey(request) === key);
  const isSignIn =
    asked.request.verb === "list" &&
    !("end" in asked.request.request) &&
    asked.request.request.start &&
    "result" in answer &&
    "status" in answer.result &&
    answer.result.status === "stored";
  const isNoList =
    "result" in answer && "status" in answer.result && answer.result.status === "no_list";
  const listSince = isNoList ? (after.mayListSince ?? after.stands.get("list")) : undefined;
  const isHeld =
    "result" in answer &&
    "retry_after_ms" in answer.result &&
    answer.result.retry_after_ms !== undefined &&
    hasMoreToRead(after);
  return {
    ...after,
    stands: moves(after.stands, key, isOut || isHeld, now),
    mayStandSince:
      key === "mail" ? (mail === "perhaps" ? mailSince(after) : undefined) : after.mayStandSince,
    mayListSince: key === "list" ? listSince : after.mayListSince,
    signedAt: isSignIn ? now : after.signedAt,
  };
}

const owesFrom = (facts: Facts, now: number): Facts => ({
  ...facts,
  owedAt: startOwed(facts) ? (facts.owedAt ?? now) : undefined,
  receiptOwedAt: duePlace(facts) > facts.confirmedPlace ? (facts.receiptOwedAt ?? now) : undefined,
});

const refusedStand = (facts: Facts, now: number): Facts => {
  const { bad, confirmedPlace } = facts;
  const owed = [
    ...(bad.has("list") && startOwed(facts) ? ["list"] : []),
    ...(bad.has("receipt") && ownPlace(facts) > confirmedPlace ? ["receipt"] : []),
  ];
  return owed.length === 0
    ? facts
    : { ...facts, stands: owed.reduce((stands, key) => begins(stands, key, now), facts.stands) };
};

/** @internal Where nothing asks for a read any more, a lost answer to one that is out is no standstill. The word of a heartbeat that
 * gaps wait asks for one until a page has come, and so does the question which mailbox stands. Where the service refuses the reads,
 * none goes out, and the standstill begins once something asks for one: also a sign-in since the last page, and a message that only
 * a dropped copy has shown. Nor does a receipt or a sign-in go out where the service refuses those, so what is still owed after an
 * answer stands still from then on. */
export function readsRest(before: Facts, { host, now }: Pick<Seen, "host" | "now">): Facts {
  const facts = owesFrom(refusedStand(before, now), now);
  const isAsked =
    isReadOwed(facts) ||
    facts.hasGapWord ||
    facts.doubts.size > 0 ||
    holdingSurely(facts).length > 0 ||
    isReadingHeld(facts, host);
  const isAskedAgain = (facts.startNeededAfter ?? 0) > facts.pagedAt;
  if (facts.bad.has("mail") && (isAsked || isAskedAgain))
    return { ...facts, stands: begins(facts.stands, "mail", now) };
  if (!facts.stands.has("mail") || isAsked) return facts;
  return { ...facts, stands: new Map([...facts.stands].filter(([key]) => key !== "mail")) };
}

const mailSince = ({ mayStandSince, stands }: Facts): number | undefined =>
  mayStandSince ?? stands.get("mail") ?? stands.get(CONNECTION);

const isConfirming = (key: string): boolean => key === "receipt" || key.startsWith("refuse/");

/** @internal The host hears of a standstill only where something has stood still for two minutes, or can have for a library that
 * still knows what a page has shown. What the host has put off stands still since the host was first asked. While the host has a
 * save or the question for its whole list, the mail stands still since a sign-in is owed. */
export function toldFaults(
  before: Facts,
  { host, now }: Seen,
  isListWithHost: boolean
): readonly string[] {
  const facts = owesFrom(before, now);
  const { mayListSince, mayStandSince, owedAt = now, putOff, stands } = facts;
  if (isListWithHost && now - owedAt >= STILL_MS) return [];
  const names = new Set([...host.open.map(({ name }) => name), ...putOff.keys()].map(hostCall));
  if (mayStandSince !== undefined && now - mayStandSince >= STILL_MS) return [];
  if (mayListSince !== undefined && now - Math.max(mayListSince, owedAt) >= STILL_MS) return [];
  const isStill = [...stands].some(
    ([key, since]) =>
      !isConfirming(key) &&
      now - (key === "list" ? Math.max(since, owedAt) : since) >= STILL_MS &&
      (!key.startsWith("host ") || names.has(key))
  );
  return isStill
    ? []
    : ["silence: the host hears of a standstill, and nothing has stood still for two minutes"];
}

/** @internal The same for the word on the receipts. */
export function toldReceiptFaults({ stands }: Facts, { now }: Seen): readonly string[] {
  return [...stands].some(([key, since]) => isConfirming(key) && now - since >= STILL_MS)
    ? []
    : ["silence: the host hears that its receipts stand still, and none has for two minutes"];
}

/** @internal Reads that bring nothing for two minutes are told, whatever else has an answer, and so is a receipt without one. */
export function silenceDemands(facts: Facts, now: number): readonly string[] {
  const since = facts.stands.get("mail");
  const receiptSince = facts.stands.get("receipt");
  const faults: string[] = [];
  if (
    !facts.isSilent &&
    isReadOwed(facts) &&
    since !== undefined &&
    now - Math.max(since, facts.signedAt) >= STILL_MS
  )
    faults.push("silence: the reads stand still for two minutes, and the host does not hear of it");
  if (!facts.isSilent && facts.question === "open" && now - (facts.owedAt ?? now) >= STILL_MS)
    faults.push(
      "silence: the mail waits two minutes for the host's whole list, and the host does not hear of it"
    );
  if (
    !facts.isReceiptSilent &&
    duePlace(facts) > facts.confirmedPlace &&
    receiptSince !== undefined &&
    now - Math.max(receiptSince, facts.receiptOwedAt ?? now) >= STILL_MS
  )
    faults.push(
      "silence: a receipt stands still for two minutes, and the host does not hear of it"
    );
  return faults;
}

/** @internal When the host has asked for each of its changes. */
export type AskedAt = ReadonlyMap<string, number>;

/** @internal Each word of the host on a topic is a wish of its own, and only its own age counts. */
export function silentChangeFaults(
  { deferred }: Facts,
  topics: readonly string[],
  { changes }: Host,
  now: number,
  askedAt: AskedAt
): readonly string[] {
  const open = topics
    .filter((topic) => !isDeferred(deferred, topic))
    .map((topic) => changes.filter((one) => one.topic === topic));
  if (open.some((words) => words.length === 0))
    return ["silence: the host hears that a topic waits, and no change of it is open"];
  const isYoung = ({ id }: Host["changes"][number]) => now - (askedAt.get(id) ?? 0) < STILL_MS;
  return open.some((words) => words.every(isYoung))
    ? ["silence: the host hears that a change waits, and it has not waited for two minutes"]
    : [];
}
