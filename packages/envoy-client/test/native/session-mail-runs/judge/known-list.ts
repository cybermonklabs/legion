import type {
  HeartbeatMail,
  SessionList,
  SessionListChange,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import type { ListAt } from "../client";
import type { Call } from "../events";
import type { Known, SentWith, Wish } from "./known";
import { LONGER } from "./lanes";

export type ListCall = Extract<Call, { readonly verb: "list" }>;
export type ListRequest = SessionListChange;

export function atOf(list: SessionList): ListAt {
  return { logId: list.log_id, listSeq: list.list_seq };
}

export function changeOf(call: ListCall): ListRequest | undefined {
  return "end" in call.request ? undefined : call.request;
}

export function hearLog({ list }: Known, logId: string): void {
  if (list.at === undefined || list.at.logId === logId || list.pastLogs.has(logId)) return;
  list.heardLog = logId;
}

export function hearListState(
  known: Known,
  heard: Extract<HeartbeatMail, { readonly state: "known" }>,
  sentAt: number
): void {
  const { list } = known;
  if (sentAt < list.lastAnswerAt || list.at === undefined) return;
  hearLog(known, heard.log_id);
  if (heard.replaces_wanted) list.owesStart = true;
}

/** The changes that a `stored` answer to `request` settles: each older word on its topics too. */
export function settledBy(
  { list }: Known,
  request: ListRequest,
  sent: SentWith,
  later: readonly string[]
): Wish[] {
  const carried = new Set([...request.add, ...request.remove]);
  return list.wishes.filter(({ change, turn, isAnswered }) => {
    const { topic, kind } = change;
    if (isAnswered || turn >= sent.turn || !carried.has(topic) || later.includes(topic))
      return false;
    return !request.whole || kind === "follow";
  });
}

/** The first definite answer to any try of one call. */
export function hearList(
  known: Known,
  call: ListCall,
  sent: SentWith,
  result: SessionListResult,
  now: number
): void {
  const { list, rights } = known;
  const request = changeOf(call);
  if (request === undefined || result.status === "ended") return;
  list.lastAnswerAt = now;
  list.holdsReads = false;
  if (result.status === "no_list") {
    list.owesStart = true;
    list.heardLog = undefined;
    if (request.whole && list.recovery !== undefined) return;
    const { base } = request;
    const isKnown = base !== null && list.topics !== undefined;
    list.recovery = {
      base: base === null ? undefined : { logId: base.log_id, listSeq: base.list_seq },
      topics: isKnown ? list.topics : undefined,
      isGone: false,
    };
    return;
  }
  const at = atOf(result.list);
  const before = list.at;
  if (before !== undefined && before.logId !== at.logId) list.pastLogs.add(before.logId);
  const isHeard = list.heardLog === at.logId;
  if (list.heardLog !== undefined && (isHeard || list.pastLogs.has(list.heardLog))) {
    list.heardLog = undefined;
  }
  list.listId = result.list.list_id;
  if (result.status === "stored") {
    hearStored(known, request, sent, result, now);
    list.context = call.context;
  } else {
    const isOtherLog = before !== undefined && before.logId !== at.logId;
    list.owesStart = list.owesStart || list.recovery !== undefined || isHeard || isOtherLog;
    list.context = result.context_id;
  }
  list.recovery = undefined;
  if (list.context === rights.context && list.threshold?.logId !== at.logId) {
    if (result.status === "stored") list.threshold = { logId: at.logId, seq: at.listSeq };
  }
  list.at = at;
  list.topics = result.list.topics;
  list.owedSave = { list: result.list, at, call };
}

function hearStored(
  known: Known,
  request: ListRequest,
  sent: SentWith,
  result: Extract<SessionListResult, { readonly status: "stored" }>,
  now: number
): void {
  const { list } = known;
  const later = result.later?.topics ?? [];
  for (const wish of settledBy(known, request, sent, later)) wish.isAnswered = true;
  for (const topic of request.add) list.later.delete(topic);
  const wait = result.later?.retry_after_ms ?? 0;
  for (const topic of later)
    list.later.set(topic, { least: now + wait, most: now + wait * LONGER });
  if (request.start) list.owesStart = false;
  list.owesRights = false;
  list.isNew = false;
}
