import type { SessionList, SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { gapName, type Host } from "./host";
import { namedRow } from "./overtaken";
import { hears, leftIn, type Moment } from "./removals";
import { addsBack, isOfOtherStay, savedSoon } from "./restoration";
import { atOf, isAt, type ListRequest } from "./types";

/** @internal A list that is taken in only once the host has named its own. */
export interface WaitingList {
  readonly list: SessionList;
  readonly sent: Moment;
  readonly isByMark: boolean;
  readonly gap?: SessionMailPageGap | undefined;
}

/** @internal Whether a `changed` list needs the host's own list first: because of a loss, or because the host's mark says so. */
export function hostQuestionOf(
  request: Exclude<ListRequest, { readonly end: true }>,
  list: SessionList,
  { at, isAsked }: Pick<Host, "at" | "isAsked">,
  lost?: Facts["lost"]
): "loss" | "mark" | undefined {
  const { base, start, whole } = request;
  if (lost?.isNamed && lost.cameBy === list.came_by) return undefined;
  const isOtherLog = base?.log_id !== list.log_id;
  const isOther = isOtherLog || isOfOtherStay(at, list);
  if (base !== null && !isOtherLog && list.list_seq < base.list_seq) return "loss";
  if (base !== null && isOther && whole) return "loss";
  return isOther && start && !whole && isAsked ? "mark" : undefined;
}

export function takesIn(
  facts: Facts,
  list: SessionList,
  {
    sent,
    added = [],
    named = [],
    later = [],
    gap,
  }: {
    readonly sent: Moment;
    readonly added?: readonly string[];
    readonly named?: readonly string[];
    readonly later?: readonly string[];
    readonly gap?: SessionMailPageGap | undefined;
  },
  { at, changes, isAsked, topics: saved }: Host
): Facts {
  const { waitingList: _waitingList, expected, listObservations, ...rest } = facts;
  const removals = hears(facts.removals, {
    takenOff: list.taken_off,
    at: list,
    sent,
    list,
    added,
    saved: named,
  });
  const topics = leftIn(removals, list);
  const isSaved =
    !isAsked &&
    expected.length === 0 &&
    isAt(at, atOf(list)) &&
    at?.cameBy === list.came_by &&
    saved.join("\n") === topics.join("\n");
  const told = [...removals.told.keys()];
  const isAddBack = listObservations.some(
    (one) => one.list === list && !one.isUnknown && addsBack(one)
  );
  const isAdopted = isAt(expected.at(-1) ?? at, atOf(list));
  const owed =
    gap === undefined || isAdopted ? {} : { gap: { name: gapName(gap), isMarked: isAsked } };
  return {
    ...rest,
    lost: undefined,
    waitingList: undefined,
    removals,
    expected: isSaved
      ? expected
      : [...expected, { ...atOf(list), topics, changes, later, isAddBack, promised: [], ...owed }],
    listObservations: listObservations.map((one) =>
      one.list === list
        ? {
            ...one,
            told,
            host: savedSoon(facts, { ...(at && { at }), changes, isAsked, topics: saved }),
          }
        : one
    ),
  };
}

/** @internal The host has named its own list, or nothing asks for it any more. */
export function takesWaiting(facts: Facts, host: Host): Facts {
  const { waitingList } = facts;
  return waitingList === undefined ? facts : takesIn(facts, waitingList.list, waitingList, host);
}

/** @internal The host has named its whole list, or has said that it does not know it. */
export const hostNamed = (facts: Facts, host: Host): Facts =>
  takesWaiting(
    {
      ...facts,
      question: "answered",
      lost: facts.lost && { ...facts.lost, isNamed: true },
      overtaken: namedRow(facts.overtaken, host),
    },
    host
  );
