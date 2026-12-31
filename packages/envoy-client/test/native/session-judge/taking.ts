import type { SessionList } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Host } from "./host";
import { hears, leftIn, type Moment } from "./removals";
import { addsBack } from "./restoration";
import type { ListRequest } from "./types";

/** @internal A list that is taken in only once the host has named its own. */
export interface WaitingList {
  readonly list: SessionList;
  readonly sent: Moment;
  readonly isByMark: boolean;
}

/** @internal Whether a `changed` list needs the host's own list first: because of a loss, or because the host's mark says so. */
export function hostQuestionOf(
  request: Exclude<ListRequest, { readonly end: true }>,
  list: SessionList,
  isAsked: boolean
): "loss" | "mark" | undefined {
  const { base, start, whole } = request;
  const isOther = base?.log_id !== list.log_id;
  if (base !== null && (isOther ? whole : list.list_seq < base.list_seq)) return "loss";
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
  }: {
    readonly sent: Moment;
    readonly added?: readonly string[];
    readonly named?: readonly string[];
    readonly later?: readonly string[];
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
    at?.logId === list.log_id &&
    at.listSeq === list.list_seq &&
    saved.join("\n") === topics.join("\n");
  const told = [...removals.told.keys()];
  const isAddBack = listObservations.some(
    (one) => one.list === list && !one.isUnknown && addsBack(one)
  );
  return {
    ...rest,
    waitingList: undefined,
    removals,
    expected: isSaved
      ? expected
      : [
          ...expected,
          { logId: list.log_id, listSeq: list.list_seq, topics, changes, later, isAddBack },
        ],
    listObservations: listObservations.map((one) =>
      one.list === list ? { ...one, told, host: { changes, isAsked, topics: saved } } : one
    ),
  };
}

/** @internal The host has named its own list, or nothing asks for it any more. */
export function takesWaiting(facts: Facts, host: Host): Facts {
  const { waitingList } = facts;
  return waitingList === undefined ? facts : takesIn(facts, waitingList.list, waitingList, host);
}
