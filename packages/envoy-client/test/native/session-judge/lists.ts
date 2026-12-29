import type { SessionListResult } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Host } from "./host";
import type { SessionRequest } from "./types";
import { newestOf } from "./news";

type ListRequest = Extract<SessionRequest, { verb: "list" }>["request"];

export function listFaults(facts: Facts, request: ListRequest, host: Host): readonly string[] {
  const faults: string[] = [];
  const isSaved =
    !("base" in request) ||
    request.base === null ||
    (host.at?.logId === request.base.log_id && host.at.listSeq === request.base.list_seq);
  const waits = newestOf(host.changes);
  const isAddedBack = host.topics.some(
    (topic) => waits.get(topic) === "follow" && !facts.ownList?.topics.includes(topic)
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

export function listedFacts(
  facts: Facts,
  call: number,
  result: SessionListResult,
  request: ListRequest
): Facts {
  if (call <= facts.listResetThrough)
    return result.status === "no_list" ? { ...facts, noList: call, mayAsk: true } : facts;
  const { had, newest, ownList, refusedTopics, rights, slept } = facts;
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
    mayAsk: facts.mayAsk || isLower || isNoList,
    ownList: list ?? ownList,
    logHeard: list?.log_id ?? facts.logHeard,
  };
  if (isNoList) next = { ...next, slept: { ...slept, isLost: true, after: undefined } };
  if (isNoList || isLower) next = { ...next, had: { ...had, since: newest + 1 } };
  if (isNoList) next = { ...next, invalidatedThrough: newest };
  if (result.status !== "stored") return next;
  const first = facts.firstList;
  next = {
    ...next,
    storedList: { call, rights, list: result.list },
    mayAsk: false,
    firstList:
      first === undefined ||
      first.rights !== rights ||
      first.list.log_id !== result.list.log_id ||
      first.list.list_seq > result.list.list_seq
        ? { rights, list: result.list }
        : first,
    refusedTopics: new Set([...refusedTopics, ...result.refused.map(({ topic }) => topic)]),
  };
  if (!slept.isLost) return next;
  return {
    ...next,
    slept: {
      isLost: false,
      after: "new_session" in request && request.new_session ? undefined : newest,
      gaps: new Map(),
    },
  };
}
