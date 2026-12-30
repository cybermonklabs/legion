import type { SessionListResult } from "@legion/contracts/envoy-native";
import { callKey, type Facts, movesTo } from "./facts";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { confirmedFacts, pageFacts } from "./pages";
import { SESSION } from "./context";
import type { SessionAnswer } from "./types";
import { startOwed } from "./restoration";

type Result = Extract<SessionAnswer, { readonly result: unknown }>["result"];

function isListResult(result: Result): result is SessionListResult {
  return (
    "status" in result &&
    (result.status === "no_list" ||
      result.status === "ended" ||
      ("list" in result && (result.status === "changed" || "refused" in result)))
  );
}

/** @internal Only the first matching answer on the call's own connection may change its observations. */
export function answerFacts(
  facts: Facts,
  call: number,
  answer: SessionAnswer,
  reads: readonly number[],
  seen: Seen
): Facts {
  const asked = facts.open.get(call);
  if (asked === undefined || asked.id !== answer.request_id || asked.link !== facts.link)
    return facts;
  const request = asked.request;
  const key = callKey(request);
  const isList = request.verb === "list" && !("end" in request.request);
  const isDefinite =
    isList &&
    ("refusal" in answer
      ? answer.refusal.code === "list_too_large"
      : isListResult(answer.result));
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
  if (!isDefinite && lastAnswered > call) return next;
  next = {
    ...next,
    answeredCalls: new Map(next.answeredCalls).set(key, Math.max(lastAnswered, ...endedCalls)),
  };
  if ("refusal" in answer) {
    const { code, retry_after_ms, mailbox_id } = answer.refusal;
    if (code === "unavailable")
      return {
        ...next,
        waits: new Map(next.waits).set(key, { call, at: seen.now, ms: retry_after_ms ?? 1_000 }),
      };
    next = { ...next, progress: next.progress + 1 };
    if (code === "other_mailbox" && typeof mailbox_id === "string")
      return movesTo(next, mailbox_id);
    if (code === "no_list" && request.verb === "mail")
      return { ...next, startNeededAfter: next.newest };
    if (code !== "no_list" && code !== "list_too_large")
      return { ...next, bad: new Set([...next.bad, key]) };
    return next;
  }
  next = {
    ...next,
    progress: next.progress + 1,
    bad: lastAnswered > call ? next.bad : new Set([...next.bad].filter((other) => other !== key)),
    waits: new Map(
      [...next.waits].filter(([other, wait]) => other !== key || wait.call > call)
    ),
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
  if (request.verb === "list" && isListResult(answer.result)) {
    const result = listedFacts(next, call, answer.result, request.request);
    return answer.result.status === "changed"
      ? {
          ...result,
          mayAsk:
            result.mayAsk ||
            (seen.host.isAsked &&
              "base" in request.request &&
              request.request.start &&
              (request.request.base === null ||
                request.request.base.log_id !== answer.result.list.log_id)),
          listObservations: [
            {
              call,
              request: request.request,
              list: answer.result.list,
              host: {
                changes: seen.host.changes,
                topics: seen.host.topics,
                isAsked: seen.host.isAsked,
              },
              needsStart: startOwed(facts) && !("end" in request.request) && request.request.start,
              wasSaved: false,
            },
          ],
        }
      : { ...result, listObservations: [] };
  }
  if (request.verb === "mail" && "copies" in answer.result) {
    if (
      asked.store === "" &&
      request.request.after.size === 0 &&
      facts.store !== "" &&
      answer.result.mailbox_id !== facts.store
    )
      return { ...next, resolveAfter: call };
    return pageFacts(next, call, answer.result, seen.now);
  }
  if (request.verb === "receipt" && "places" in answer.result)
    return confirmedFacts(
      next,
      answer.result.mailbox_id,
      answer.result.places.get(SESSION)?.seq ?? 0n,
      request.request,
      reads
    );
  return next;
}
