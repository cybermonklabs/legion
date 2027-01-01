import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../consumer-delivery";
import type { LedgerState } from "../delivery-ledger";
import { rememberedTopics } from "../stream-topics";
import type { FollowLists, FollowPayload, HostRecordPayloads, RecordView } from "./records";

const UNBOUND_STREAM = "legacy-unbound";

const LISTS = ["topics", "asked", "unfollowed", "unreleasedShortKeys"] as const;

type FollowSets = Readonly<Record<(typeof LISTS)[number], Set<string>>> & {
  readonly rowTaken: boolean;
};

export interface SavedFollows {
  readonly state: LedgerState | undefined;
  readonly asked: readonly string[];
  readonly position: ConsumerDeliverySnapshot | undefined;
  readonly addedAt: ReadonlyMap<string, number>;
  readonly leftAt: ReadonlyMap<string, number>;
}

function setsOf(
  lists: (FollowLists & { readonly rowTaken?: true | undefined }) | undefined
): FollowSets {
  return {
    rowTaken: lists?.rowTaken === true,
    topics: new Set(lists?.topics),
    asked: new Set(lists?.asked),
    unfollowed: new Set(lists?.unfollowed),
    unreleasedShortKeys: new Set(lists?.unreleasedShortKeys),
  };
}

function changed(sets: FollowSets | undefined, change: FollowPayload): FollowSets {
  if (change.operation === "replace") return setsOf(change);
  const isRowTaken = sets?.rowTaken === true || change.rowTaken === true;
  const next = setsOf(isRowTaken ? { rowTaken: true } : undefined);
  for (const list of LISTS) {
    for (const topic of sets?.[list] ?? []) next[list].add(topic);
    for (const topic of change.removed[list] ?? []) next[list].delete(topic);
    for (const topic of change.added[list] ?? []) next[list].add(topic);
  }
  for (const topic of change.added.topics ?? []) {
    for (const form of topicForms(normalizeSubscriptionTopic(topic))) next.unfollowed.delete(form);
  }
  for (const topic of change.removed.topics ?? []) {
    if (!next.topics.has(topic)) next.asked.delete(normalizeSubscriptionTopic(topic));
  }
  return next;
}

const namesAlone = (change: FollowPayload): boolean =>
  change.operation === "change" &&
  [change.added, change.removed].every((lists) =>
    LISTS.every((list) => list === "asked" || lists[list] === undefined)
  );

export function unfollowChange(topics: readonly string[]): FollowPayload {
  const unfollowed = new Set(rememberedTopics(topics).map(normalizeSubscriptionTopic));
  return {
    operation: "change",
    added: { unfollowed: [...unfollowed] },
    removed: { topics: [...topics] },
  };
}

export function followsAfter(state: LedgerState | undefined, change: FollowPayload): LedgerState {
  return stateOf(changed(setsOf(state), change));
}

export function withoutEmptyTopics<Saved extends object>(saved: Saved, leftOut: () => void): Saved {
  let isLeftOut = false;
  const named: Saved = JSON.parse(JSON.stringify(saved), (key, value: unknown) => {
    const isTimeOfEmpty = key === "" && typeof value === "number";
    const isListWithEmpty = Array.isArray(value) && value.includes("");
    isLeftOut ||= isTimeOfEmpty || isListWithEmpty;
    if (isTimeOfEmpty) return undefined;
    return isListWithEmpty ? value.filter((topic) => topic !== "") : value;
  });
  if (isLeftOut) leftOut();
  return named;
}

export function savedFollows({ records }: Pick<RecordView, "records">): SavedFollows {
  let sets: FollowSets | undefined;
  let isListed = false;
  let position: ConsumerDeliverySnapshot | undefined;
  const timesAtEnd = new Map<string, number>();
  const addedAt = new Map<string, number>();
  const leftAt = new Map<string, number>();
  for (const { record } of records) {
    if (record?.kind === "follow-change") {
      const change = record.payload;
      const before = sets;
      sets = changed(before, change);
      isListed ||= !namesAlone(change);
      for (const topic of sets.topics) {
        if (before?.topics.has(topic) !== true) addedAt.set(topic, record.recordedAt);
      }
      for (const topic of before?.topics ?? []) {
        if (!sets.topics.has(topic)) leftAt.set(topic, record.recordedAt);
        const since = timesAtEnd.get(topic) ?? position?.follows[topic];
        if (since !== undefined && !sets.topics.has(topic)) timesAtEnd.set(topic, since);
      }
      if (change.operation === "replace" && change.since !== undefined) {
        position = {
          resume: position?.resume,
          follows: { ...change.since },
          ended: change.ended && { ...change.ended },
        };
      }
    }
    if (record?.kind !== "relay-position") continue;
    const { consumer, sequence, follows, ended, drain } = record.payload;
    const resume =
      consumer === UNBOUND_STREAM ? position?.resume : { stream_id: consumer, seq: sequence };
    if (follows === undefined) {
      position = { ...position, follows: position?.follows ?? {}, resume };
      continue;
    }
    const times = { ...follows };
    for (const topic of sets?.topics ?? []) {
      const ended = timesAtEnd.get(topic);
      const since = ended ?? position?.follows[topic];
      if (since === undefined) continue;
      if (ended !== undefined && (times[topic] ?? 0) > ended) timesAtEnd.delete(topic);
      else times[topic] = since;
    }
    position = {
      resume,
      follows: times,
      ended: ended && { ...ended },
      drain: drain && { ...drain, owed: [...drain.owed] },
    };
  }
  return {
    state: sets !== undefined && isListed ? stateOf(sets) : undefined,
    asked: [...(sets?.asked ?? [])],
    position,
    addedAt,
    leftAt,
  };
}

function stateOf({
  topics,
  asked,
  unfollowed,
  unreleasedShortKeys,
  rowTaken,
}: FollowSets): LedgerState {
  return {
    topics: [...topics],
    ...(asked.size === 0 ? {} : { asked: [...asked] }),
    ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed] }),
    ...(unreleasedShortKeys.size === 0 ? {} : { unreleasedShortKeys: [...unreleasedShortKeys] }),
    ...(rowTaken ? { rowTaken } : {}),
  };
}

export function followChange(
  saved: LedgerState | undefined,
  next: LedgerState
): FollowPayload | undefined {
  const [before, after] = [setsOf(saved), setsOf(next)];
  const missingFrom = (from: FollowSets, sets: FollowSets): FollowLists =>
    Object.fromEntries(
      LISTS.flatMap((list) => {
        const topics = [...sets[list]].filter((topic) => !from[list].has(topic));
        return topics.length === 0 ? [] : [[list, topics]];
      })
    );
  const [added, removed] = [missingFrom(before, after), missingFrom(after, before)];
  const taken = after.rowTaken && !before.rowTaken ? { rowTaken: true as const } : {};
  return Object.keys({ ...added, ...removed, ...taken }).length === 0
    ? undefined
    : { operation: "change", added, removed, ...taken };
}

export function relayPosition({
  resume,
  ...position
}: ConsumerDeliverySnapshot): HostRecordPayloads["relay-position"] {
  return {
    ...position,
    consumer: resume?.stream_id ?? UNBOUND_STREAM,
    sequence: resume?.seq ?? 0,
  };
}
