import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import { deferralFaults } from "./deferral";
import type { Facts } from "./facts";
import { type Host, newestOf } from "./host";
import { requestFaults } from "./removals";
import { addsBack, restoredTopics, savedSoon } from "./restoration";
import { tooLargeFaults } from "./too-large";
import { atOf, isAt, type ListRequest, type TopicChange } from "./types";

export function listFaults(
  facts: Facts,
  request: ListRequest,
  host: Host,
  now: number
): readonly string[] {
  const faults = [...requestFaults(facts.removals, request, host, facts.deferred)];
  if (!("end" in request))
    faults.push(
      ...deferralFaults(facts.deferred, request, host, now),
      ...tooLargeFaults(facts.tooLarge, request, host)
    );
  const isSaved =
    !("base" in request) || request.base === null || isAt(host.at, atOf(request.base));
  const waits = newestOf(host.changes);
  const isAddedBack = facts.listObservations.some(
    (one) => addsBack(one) && restoredTopics(one).some((topic) => waits.get(topic) === "follow")
  );
  if (facts.slept.isLost && "whole" in request && !request.whole && !isSaved && isAddedBack)
    faults.push(
      "follows: a topic is added back, and the sign-in goes out before the host saved it"
    );
  if (facts.slept.isLost && "start" in request && !request.start)
    faults.push("follows: a list was lost, and a change goes out before the sign-in");
  if ("whole" in request && request.whole && !request.new_session && !host.isAsked)
    faults.push(
      "follows: a whole list goes out before the host has saved that it was asked for it"
    );
  if ("whole" in request && request.whole) faults.push(...wholeFaults(facts, request, host));
  if (!("end" in request) && isOtherWriting(facts, request, host))
    faults.push("calls: a base has a write that no answer has brought with its number");
  return faults;
}

function isOtherWriting(
  { ownList }: Facts,
  { base }: Pick<Exclude<ListRequest, { readonly end: true }>, "base">,
  { at }: Host
): boolean {
  const named = [...(at === undefined ? [] : [at]), ...(ownList === null ? [] : [atOf(ownList)])];
  const same = named.filter(
    ({ logId, listSeq }) => logId === base?.log_id && listSeq === base.list_seq
  );
  return same.length > 0 && same.every(({ write }) => write !== base?.write);
}

/** @internal The library makes a follow under this id where the service has put a topic of the list into `later`. */
const isMade = ({ id, topic }: TopicChange): boolean => id.endsWith(`/${topic}`);

/** @internal The service looks for a loss of a topic only where a whole list names it. So one on a known base names each follow
 * that waits and that the service had before, also where the host has followed the topic again since, and a new follow goes in a
 * call of its own. */
function wholeFaults(
  facts: Facts,
  { add, base, came_by, last_write }: Exclude<ListRequest, { readonly end: true }>,
  host: Host
): readonly string[] {
  const { expected, lost, refusals, removals } = facts;
  if (lost === undefined) return [];
  const faults: string[] = [];
  if (last_write !== lost.lastWrite || (came_by ?? null) !== (lost.cameBy ?? null))
    faults.push("calls: a whole list does not carry the words of the answer that asked for it");
  if (base === null || lost.isNamed) return faults;
  const { at } = savedSoon(facts, host);
  if (at !== undefined && at.cameBy !== lost.cameBy)
    faults.push("follows: a list for another stay goes out before the host has named its topics");
  if (expected.length > 0) return faults;
  for (const word of new Map(host.changes.map((one) => [one.topic, one])).values()) {
    const { id, kind, topic } = word;
    const words = host.changes.filter((one) => one.topic === topic);
    const isKnown = words
      .slice(words.findLastIndex((one) => one.kind === "unfollow") + 1)
      .some((one) => one.wasFollowed || isMade(one));
    const isDue = removals.due.some((one) => one.topic === topic);
    if (kind === "unfollow" || refusals.settled.has(id) || isDue) continue;
    if (isKnown && !add.includes(topic))
      faults.push("follows: a whole list leaves out a follow that waits for its answer");
    if (!isKnown && add.includes(topic) && !host.topics.includes(topic))
      faults.push("follows: a whole list on a known base takes a new follow along");
  }
  return faults;
}

/** @internal The end names the list of the newest call that an answer has named, also where nothing else in it counts. */
export const namedBy = (
  { newestListCall, newestListId }: Pick<Facts, "newestListCall" | "newestListId">,
  call: number,
  list: SessionList | null | undefined
): Pick<Facts, "newestListCall" | "newestListId"> =>
  list && call > newestListCall
    ? { newestListId: list.list_id, newestListCall: call }
    : { newestListId, newestListCall };

/** @internal A sign-in takes the place of each list from before it was owed: their answers settle nothing any more. */
export function replacesOlder(facts: Facts): Facts {
  const through = facts.startNeededAfter ?? 0;
  return through > facts.listResetThrough
    ? { ...facts, listResetThrough: through, trying: new Set() }
    : facts;
}

export function listedFacts(
  facts: Facts,
  call: number,
  result: SessionListResult,
  request: ListRequest
): Facts {
  const { had, newest, ownList, rights, slept } = facts;
  const isNoList = result.status === "no_list";
  const list = "list" in result ? result.list : null;
  const base = "base" in request ? request.base : null;
  const own = ownList !== null && ownList.log_id === list?.log_id ? ownList : base;
  const isLower =
    result.status === "changed" &&
    own !== null &&
    (own.log_id !== result.list.log_id || own.list_seq > result.list.list_seq);
  let next: Facts = {
    ...facts,
    noList: isNoList ? call : facts.noList,
    isRecovering: isNoList || (list === null && facts.isRecovering),
    mayAsk: facts.mayAsk || isLower || isNoList,
    ownList: list ?? ownList,
    logHeard: list?.log_id ?? facts.logHeard,
    holdsList: list !== null || facts.holdsList,
    ...namedBy(facts, call, list),
    otherNamedAt:
      list !== null && call > (facts.otherNamedAt ?? 0) ? undefined : facts.otherNamedAt,
    lost:
      result.status === "no_list"
        ? {
            lastWrite: result.last_write,
            cameBy: result.came_by,
            isNamed: facts.lost?.isNamed === true && facts.lost.cameBy === result.came_by,
          }
        : facts.lost,
  };
  if (isNoList)
    next = {
      ...next,
      slept: { ...slept, isLost: true, after: undefined, from: undefined, isShown: false },
    };
  if (isNoList || isLower) next = { ...next, had: { ...had, since: newest + 1 } };
  if (isLower && own?.log_id !== list?.log_id) next = { ...next, otherLogAt: newest };
  if (isNoList) {
    const { refusedReads } = facts;
    const isFirst = refusedReads.tries < 2;
    next = {
      ...next,
      invalidatedThrough: newest,
      refusedReads: isFirst ? { ...refusedReads, at: 0 } : refusedReads,
    };
  }
  if (result.status !== "stored") return next;
  const first = facts.firstList;
  next = {
    ...next,
    storedList: { call, rights, list: result.list },
    mayAsk: false,
    firstList:
      first === undefined || first.rights !== rights || first.list.log_id !== result.list.log_id
        ? { rights, list: result.list }
        : first,
  };
  if (!slept.isLost) return next;
  const from = "new_session" in request && request.new_session ? undefined : (slept.from ?? newest);
  const gaps = new Map(
    [...slept.gaps].map(([gap, word]) => [gap, word === "has to" ? "may" : word] as const)
  );
  return {
    ...next,
    slept: { ...slept, isLost: false, after: slept.isShown ? undefined : from, from, gaps },
  };
}
