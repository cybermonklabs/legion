import type { SessionListResult } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import { deferredAfter } from "./deferral";
import { type Asked, callKey, type Facts } from "./facts";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { namesStore } from "./mailbox";
import { isUnreadable } from "./page-place";
import { confirmedFacts, lateFacts, pageFacts } from "./pages";
import { refusalsAfter, refusedAlone } from "./refusals";
import { startOwed } from "./restoration";
import { hostQuestionOf, takesIn } from "./taking";
import { answeredIn, loneFollow, refusedIn } from "./too-large";
import type { ListRequest, SessionAnswer } from "./types";
import { longestOf } from "./waits";

/** @internal The id of a call whose answer could not be read or came too late: no other answer to it counts, and it waits as one
 * without any. */
export const UNREAD = "";

/** A read without an answer for so long is given up, and its page counts as one that got lost. */
const GIVEN_UP_MS = 2 * 60_000;

type Result = Extract<SessionAnswer, { readonly result: unknown }>["result"];

function isListResult(result: Result): result is SessionListResult {
  return (
    "status" in result &&
    (result.status === "no_list" ||
      result.status === "ended" ||
      ("list" in result && (result.status === "changed" || "refused" in result)))
  );
}

function takesListAnswer(
  facts: Facts,
  call: number,
  request: Exclude<ListRequest, { readonly end: true }>,
  result: SessionListResult,
  {
    asked: { moment: sent, wishes },
    needsStart,
    seen: { host, now },
  }: { readonly asked: Asked; readonly needsStart: boolean; readonly seen: Seen }
): Facts {
  const next = {
    ...listedFacts(facts, call, result, request),
    listObservations: [],
    overtaken: {
      tries:
        result.status === "stored"
          ? 0
          : facts.overtaken.tries + (result.status === "changed" ? 1 : 0),
      since: result.status === "changed" ? now : undefined,
      link: facts.link,
      isFree: false,
    },
    deferred: deferredAfter(
      facts.deferred,
      request,
      "later" in result ? result.later : undefined,
      now
    ),
    tooLarge: result.status === "no_list" ? [] : facts.tooLarge,
  };
  if (result.status === "stored") {
    const open = host.changes.filter(({ id }) => wishes.has(id));
    return takesIn(
      {
        ...next,
        refusals: refusalsAfter(next.refusals, request, result, open),
        tooLarge: answeredIn(next.tooLarge, request),
      },
      result.list,
      { sent, added: request.add, named: request.saved, later: result.later?.topics ?? [] },
      host
    );
  }
  if (result.status !== "changed") return next;
  const { list } = result;
  const question = hostQuestionOf(request, list, host.isAsked);
  const { changes, isAsked, topics } = host;
  const observed: Facts = {
    ...next,
    mayAsk: next.mayAsk || question === "mark",
    listObservations: [
      {
        call,
        request,
        list,
        host: { changes, topics, isAsked },
        needsStart,
        wasSaved: false,
        told: [],
        isUnknown: false,
      },
    ],
  };
  return question === undefined
    ? takesIn(observed, list, { sent }, host)
    : { ...observed, waitingList: { list, sent, isByMark: question === "mark" } };
}

const triesOf = ({ open }: Facts, verb: SessionRequest["verb"]): number =>
  [...open.values()].filter(({ request }) => request.verb === verb).length;

/** @internal Only the first matching answer on the call's own connection may change its observations. */
export function answerFacts(
  facts: Facts,
  call: number,
  answer: SessionAnswer,
  reads: readonly number[],
  seen: Seen
): Facts {
  const asked = facts.ending?.isOut ? undefined : facts.open.get(call);
  if (asked === undefined || asked.id !== answer.request_id || asked.link !== facts.link)
    return facts;
  const request = asked.request;
  const key = callKey(request);
  const unread = { ...facts, open: new Map(facts.open).set(call, { ...asked, id: UNREAD }) };
  if (request.verb === "mail" && seen.now - asked.at >= GIVEN_UP_MS) return unread;
  const isList = request.verb === "list" && !("end" in request.request);
  const saysList =
    isList &&
    ("refusal" in answer ? answer.refusal.code === "list_too_large" : isListResult(answer.result));
  const isDefinite = saysList && call > facts.listResetThrough;
  const lastAnswered = facts.answeredCalls.get(key) ?? 0;
  const ended = [...facts.open].filter(
    ([id, one]) =>
      id === call ||
      (isDefinite &&
        one.link === facts.link &&
        one.request.verb === "list" &&
        !("end" in one.request.request))
  );
  const endedCalls = new Set(ended.map(([id]) => id));
  let next: Facts = {
    ...facts,
    open: new Map([...facts.open].filter(([id]) => !endedCalls.has(id))),
  };
  const otherStore =
    "refusal" in answer && answer.refusal.code === "other_mailbox"
      ? answer.refusal.mailbox_id
      : undefined;
  if (!isDefinite && (saysList || lastAnswered > call)) {
    if (otherStore !== undefined)
      return request.verb === "mail" ? namesStore(next, otherStore) : next;
    if (isList && lastAnswered < call && "result" in answer && "list" in answer.result)
      return { ...next, newestListId: answer.result.list?.list_id ?? next.newestListId };
    return request.verb === "mail" &&
      "result" in answer &&
      "copies" in answer.result &&
      !isUnreadable(answer.result, request.request.after)
      ? lateFacts(next, call, answer.result, request.request, seen.now)
      : next;
  }
  if (isDefinite) next = { ...next, listAnswers: next.listAnswers + 1, trying: new Set() };
  const answeredCalls = new Map(next.answeredCalls).set(
    key,
    Math.max(lastAnswered, ...endedCalls)
  );
  if (request.verb !== "mail") next = { ...next, answeredCalls };
  if ("refusal" in answer) {
    const { code, retry_after_ms } = answer.refusal;
    if (code === "unavailable")
      return {
        ...next,
        sent: new Map(
          [...next.sent].filter(([other, one]) => other !== key || one.at !== asked.at)
        ),
        waits: longestOf(next.waits, key, { call, at: seen.now, ms: retry_after_ms ?? 1_000 }),
      };
    next = { ...next, progress: next.progress + 1 };
    if (code === "list_too_large" && request.verb === "list" && !("end" in request.request)) {
      const topic = loneFollow(request.request);
      const open = seen.host.changes.filter(({ id }) => asked.wishes.has(id));
      return {
        ...next,
        tooLarge: refusedIn(next.tooLarge, request.request, open),
        refusals: topic === undefined ? next.refusals : refusedAlone(next.refusals, topic, open),
      };
    }
    if (otherStore !== undefined) return namesStore(next, otherStore);
    if (code === "no_list" && request.verb === "mail") {
      const isRepeated = [...next.open].some(
        ([id, one]) => id > call && one.request.verb === "mail"
      );
      if (isRepeated && call <= next.invalidatedThrough) return next;
      return {
        ...next,
        startNeededAfter: next.newest,
        refusedReads:
          call > next.invalidatedThrough
            ? {
                tries: Math.max(next.refusedReads.tries, triesOf(next, "mail")) + 1,
                at: seen.now,
              }
            : next.refusedReads,
      };
    }
    if (code !== "no_list") return { ...next, bad: new Set([...next.bad, key]) };
    return next;
  }
  if (
    request.verb === "mail" &&
    "copies" in answer.result &&
    isUnreadable(answer.result, request.request.after)
  )
    return unread;
  next = {
    ...next,
    progress: next.progress + 1,
    bad: lastAnswered > call ? next.bad : new Set([...next.bad].filter((other) => other !== key)),
  };
  if (request.verb === "refuse") {
    if (
      asked.store !== next.store ||
      request.request.mailbox_id !== next.store ||
      asked.target === undefined
    )
      return next;
    return {
      ...next,
      settled: new Set([...next.settled, asked.target]),
      refusing: new Map([...next.refusing].filter(([other]) => other !== key)),
    };
  }
  if (request.verb === "list" && !("end" in request.request) && isListResult(answer.result))
    return takesListAnswer(next, call, request.request, answer.result, {
      asked,
      needsStart: startOwed(facts) && request.request.start,
      seen,
    });
  if (request.verb === "mail" && "copies" in answer.result) {
    if (
      request.request.mailbox_id === undefined &&
      (asked.store === "" || call <= facts.pagedAt) &&
      request.request.after.size === 0 &&
      facts.store !== "" &&
      answer.result.mailbox_id !== facts.store
    )
      return { ...next, resolveAfter: call, isStoreOpen: true };
    return pageFacts({ ...next, answeredCalls }, call, answer.result, {
      ...seen,
      read: request.request,
    });
  }
  if (request.verb === "receipt" && "places" in answer.result)
    return confirmedFacts(
      next,
      answer.result.mailbox_id,
      answer.result.places.get(SESSION)?.seq ?? 0n,
      request.request,
      reads,
      { since: asked.at, at: seen.now, tries: triesOf(next, "receipt") },
      asked
    );
  return next;
}
