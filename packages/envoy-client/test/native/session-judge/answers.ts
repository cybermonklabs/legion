import type { SessionListResult } from "@legion/contracts/envoy-native";
import { type Asked, callKey, type Facts, waitUntil } from "./facts";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { confirmedFacts, pageFacts } from "./pages";
import { SESSION } from "./context";
import { movesTo } from "./mailbox";
import type { ListRequest, SessionAnswer } from "./types";
import { startOwed } from "./restoration";
import { refusalsAfter } from "./refusals";
import { hostQuestionOf, takesIn } from "./taking";

/** @internal No answer and no new connection shortens a wait that the service has named, and the longest one counts. */
function longestOf(
  waits: Facts["waits"],
  key: string,
  wait: { readonly call: number; readonly at: number; readonly ms: number }
): Facts["waits"] {
  const before = waits.get(key);
  return before !== undefined && waitUntil(before) > waitUntil(wait)
    ? waits
    : new Map(waits).set(key, wait);
}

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
    host,
  }: { readonly asked: Asked; readonly needsStart: boolean; readonly host: Host }
): Facts {
  const later = "later" in result ? (result.later?.topics ?? []) : [];
  const next = {
    ...listedFacts(facts, call, result, request),
    listObservations: [],
    deferred: new Set([
      ...[...facts.deferred].filter((topic) => !request.add.includes(topic)),
      ...later,
    ]),
  };
  if (result.status === "stored") {
    const open = host.changes.filter(({ id }) => wishes.has(id));
    return takesIn(
      { ...next, refusals: refusalsAfter(next.refusals, request, result, open) },
      result.list,
      { sent, added: request.add },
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
  if (!isDefinite && (saysList || lastAnswered > call)) return next;
  if (isDefinite) next = { ...next, listAnswers: next.listAnswers + 1, trying: new Set() };
  next = {
    ...next,
    answeredCalls: new Map(next.answeredCalls).set(key, Math.max(lastAnswered, ...endedCalls)),
  };
  if ("refusal" in answer) {
    const { code, retry_after_ms, mailbox_id } = answer.refusal;
    if (code === "unavailable")
      return {
        ...next,
        sent: new Map(
          [...next.sent].filter(([other, one]) => other !== key || one.at !== asked.at)
        ),
        waits: longestOf(next.waits, key, { call, at: seen.now, ms: retry_after_ms ?? 1_000 }),
      };
    next = { ...next, progress: next.progress + 1 };
    if (code === "other_mailbox" && typeof mailbox_id === "string")
      return movesTo(next, mailbox_id);
    if (code === "no_list" && request.verb === "mail")
      return {
        ...next,
        startNeededAfter: next.newest,
        refusedReads: { tries: next.refusedReads.tries + 1, at: seen.now },
      };
    if (code !== "no_list" && code !== "list_too_large")
      return { ...next, bad: new Set([...next.bad, key]) };
    return next;
  }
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
      host: seen.host,
    });
  if (request.verb === "mail" && "copies" in answer.result) {
    if (
      asked.store === "" &&
      request.request.after.size === 0 &&
      facts.store !== "" &&
      answer.result.mailbox_id !== facts.store
    )
      return { ...next, resolveAfter: call, isStoreOpen: true };
    return pageFacts(next, call, answer.result, {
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
      { since: asked.at, at: seen.now }
    );
  return next;
}
