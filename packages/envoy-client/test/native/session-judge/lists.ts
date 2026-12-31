import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import { deferralFaults } from "./deferral";
import type { Facts } from "./facts";
import { type Host, newestOf } from "./host";
import { requestFaults } from "./removals";
import { addsBack, restoredTopics } from "./restoration";
import { tooLargeFaults } from "./too-large";
import type { ListRequest } from "./types";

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
    !("base" in request) ||
    request.base === null ||
    (host.at?.logId === request.base.log_id && host.at.listSeq === request.base.list_seq);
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
