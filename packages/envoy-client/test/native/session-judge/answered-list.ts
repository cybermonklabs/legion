import type { SessionListResult } from "@legion/contracts/envoy-native";
import { confirmingAfter } from "./confirming";
import { rightsAt } from "./context";
import { deferredAfter } from "./deferral";
import type { Asked, Facts } from "./facts";
import type { Seen } from "./judge";
import { listedFacts } from "./lists";
import { rowsAfter } from "./overtaken";
import { lacksHeard } from "./projects";
import { refusalsAfter } from "./refusals";
import { savedSoon } from "./restoration";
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
    asked: { at: sentAt, moment: sent, wishes },
    needsStart,
    seen: { host, level, now },
  }: { readonly asked: Asked; readonly needsStart: boolean; readonly seen: Seen }
): Facts {
  const { context, projects } = rightsAt(level);
  const isUnderOwn =
    result.status === "stored" || (result.status === "changed" && result.context_id === context);
  const next = {
    ...listedFacts(facts, call, result, request),
    listObservations: [],
    overtaken: rowsAfter(facts, request, result, { host, now }),
    deferred:
      result.status === "stored"
        ? deferredAfter(facts.deferred, request, result.later, now)
        : facts.deferred,
    tooLarge: result.status === "no_list" ? [] : facts.tooLarge,
    confirming: confirmingAfter(facts, request, result, sent, { isUnderOwn, now, sentAt }),
    lacking: lacksHeard(
      facts.lacking,
      "lacks" in result ? result.lacks : undefined,
      isUnderOwn ? projects : undefined
    ),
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
      {
        sent,
        added: request.add,
        named: request.saved,
        later: result.later?.topics ?? [],
        gap: result.gap,
      },
      host
    );
  }
  if (result.status !== "changed") return next;
  const { gap, list } = result;
  const { at, changes, isAsked, topics } = savedSoon(next, host);
  const question = hostQuestionOf(request, list, { at, isAsked }, next.lost);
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
          ...(at && { at }),
        },
        needsStart,
        wasSaved: false,
        told: [],
        isUnknown: false,
        saysKnown:
          at === undefined &&
          !isAsked &&
          facts.noList === undefined &&
          facts.storedList === undefined,
      },
    ],
  };
  return question === undefined
    ? takesIn(observed, list, { sent, gap }, host)
    : { ...observed, waitingList: { list, sent, isByMark: question === "mark", gap } };
}
