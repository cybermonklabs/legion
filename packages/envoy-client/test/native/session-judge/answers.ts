import type { SessionListResult } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import { deferredAfter } from "./deferral";
import { heardOf } from "./ending";
import { type Asked, type Facts, GIVEN_UP_MS } from "./facts";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { namesStore } from "./mailbox";
import { rowAfter } from "./overtaken";
import { isUnreadable } from "./page-place";
import { confirmedFacts, lateFacts, namedWait, pageFacts } from "./pages";
import { refusalsAfter, refusedAlone } from "./refusals";
import { startOwed } from "./restoration";
import { hostQuestionOf, takesIn } from "./taking";
import { answeredIn, loneFollow, refusedIn } from "./too-large";
import { callKey, type ListRequest, type SessionAnswer } from "./types";
import { longestOf, olderOf } from "./waits";

/** @internal The id of a call whose answer could not be read or came too late: no other answer to it counts, and it waits as one
 * without any. */
export const UNREAD = "";

const receiptsOut = ({ open }: Facts): number =>
  [...open.values()].filter(({ request }) => request.verb === "receipt").length;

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
    overtaken: rowAfter(facts, request, result.status, { host, now }),
    deferred:
      result.status === "stored"
        ? deferredAfter(facts.deferred, request, result.later, now)
        : facts.deferred,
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

/** A receipt for a mailbox that another one has replaced is refused again, so the next one may wait for the page that says which
 * one stands. */
function leadsElsewhere(facts: Facts, store: string, { moment, request }: Asked): Facts {
  const next = namesStore(facts, store, moment);
  return {
    ...next,
    isElsewhere: next.isElsewhere || (request.verb === "receipt" && facts.left.has(store)),
  };
}

/** @internal Only the first matching answer on the call's own connection may change its observations. After the host's word that
 * ends the session, a `no_list` on a connection that has had its page leaves open whether the next one gets a page. `takesOlder` lets
 * `no_list` to a read from before a sign-in begin another one, and an older try of a refusal settle it. */
export function answerFacts(
  facts: Facts,
  call: number,
  answer: SessionAnswer,
  reads: readonly number[],
  seen: Seen,
  takesOlder = false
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
  const isOlder = lastAnswered > call && !(takesOlder && request.verb === "refuse");
  if (!isDefinite && (saysList || isOlder)) {
    if (saysList) next = { ...next, ending: heardOf(next, call) };
    if (otherStore !== undefined) return leadsElsewhere(next, otherStore, asked);
    if ("refusal" in answer && answer.refusal.retry_after_ms !== undefined) {
      const ms = answer.refusal.retry_after_ms;
      const wait = { call, at: seen.now, ms };
      return { ...next, waits: longestOf(next.waits, olderOf(key), wait) };
    }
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
  const answeredCalls = new Map(next.answeredCalls).set(key, Math.max(lastAnswered, ...endedCalls));
  const isSettled =
    "result" in answer || (request.verb !== "receipt" && answer.refusal.code !== "unavailable");
  if (request.verb !== "mail" && isSettled) next = { ...next, answeredCalls };
  if ("refusal" in answer) {
    const { code, retry_after_ms } = answer.refusal;
    if (code === "unavailable")
      return {
        ...next,
        sent: new Map(
          [...next.sent].filter(([other, one]) => other !== key || one.at !== asked.at)
        ),
        waits: longestOf(next.waits, key, {
          call,
          at: seen.now,
          ms: retry_after_ms ?? 1_000,
          target: asked.target,
        }),
      };
    next = { ...next, progress: next.progress + 1 };
    if (code === "list_too_large" && request.verb === "list" && !("end" in request.request)) {
      const topic = loneFollow(request.request);
      const open = seen.host.changes.filter(({ id }) => asked.wishes.has(id));
      return {
        ...next,
        tooLarge: refusedIn(next.tooLarge, request.request, open),
        refusals: topic === undefined ? next.refusals : refusedAlone(next.refusals, topic, open),
        deferred: new Map([...next.deferred].filter(([one]) => one !== topic)),
      };
    }
    if (otherStore !== undefined) return leadsElsewhere(next, otherStore, asked);
    if (code === "no_list" && request.verb === "mail") {
      const isRepeated = [...next.open].some(
        ([id, { request: one }]) =>
          (one.verb === "mail" && id > call && call <= next.invalidatedThrough) ||
          (one.verb === "list" &&
            !("end" in one.request) &&
            one.request.start &&
            (id > call || call <= next.invalidatedThrough))
      );
      if (isRepeated && !takesOlder) return next;
      const hasPageAtEnd = next.ending !== undefined && next.pageThrough !== undefined;
      return {
        ...next,
        startNeededAfter: hasPageAtEnd && !takesOlder ? next.startNeededAfter : next.newest,
        invalidatedThrough: next.newest,
        refusedReads:
          call > next.invalidatedThrough
            ? { tries: next.refusedReads.tries + 1, at: seen.now, link: next.link }
            : next.refusedReads,
      };
    }
    const isAbandoned = isList && call <= next.listResetThrough;
    if (code !== "no_list" && !isAbandoned) return { ...next, bad: new Set([...next.bad, key]) };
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
      return {
        ...next,
        ...namedWait(next, call, answer.result, seen.now),
        resolveAfter:
          call <= next.movedAt && next.left.has(answer.result.mailbox_id)
            ? next.resolveAfter
            : call,
        openAt: next.newest,
      };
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
      { since: asked.at, at: seen.now, most: receiptsOut(next) },
      asked
    );
  return next;
}
