import type { SessionListResult } from "@legion/contracts/envoy-native";
import { deferredAfter } from "./deferral";
import type { Asked, Facts } from "./facts";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { rowsAfter } from "./overtaken";
import { refusalsAfter } from "./refusals";
import { hostQuestionOf, takesIn } from "./taking";
import { answeredIn } from "./too-large";
import type { ListRequest, SessionAnswer } from "./types";

type Result = Extract<SessionAnswer, { readonly result: unknown }>["result"];

export function isListResult(result: Result): result is SessionListResult {
  return (
    "status" in result &&
    (result.status === "no_list" ||
      result.status === "ended" ||
      ("list" in result && (result.status === "changed" || "refused" in result)))
  );
}

/** @internal What the definite answer to a list changes, once it counts. */
export function takesListAnswer(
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
    overtaken: rowsAfter(facts, request, result.status, { host, now }),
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
        host: {
          changes: changes.filter(({ id }) => !next.refusals.settled.has(id)),
          topics,
          isAsked,
        },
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
