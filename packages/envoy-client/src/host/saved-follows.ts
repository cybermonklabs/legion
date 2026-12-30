import { normalizeSubscriptionTopic } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../consumer-delivery";
import type { LedgerState } from "../delivery-ledger";
import { expandSubscriptionTopics } from "../transport";
import type { FollowLists, FollowPayload, HostRecordPayloads, RecordView } from "./records";

const UNBOUND_STREAM = "legacy-unbound";

const LISTS = ["topics", "unfollowed", "unreleasedShortKeys"] as const;

type FollowSets = Readonly<Record<(typeof LISTS)[number], Set<string>>>;

export interface SavedFollows {
  readonly state: LedgerState | undefined;
  readonly position: ConsumerDeliverySnapshot | undefined;
}

function setsOf(lists: FollowLists | undefined): FollowSets {
  return {
    topics: new Set(lists?.topics),
    unfollowed: new Set(lists?.unfollowed),
    unreleasedShortKeys: new Set(lists?.unreleasedShortKeys),
  };
}

function changed(sets: FollowSets | undefined, change: FollowPayload): FollowSets {
  if (change.operation === "replace") return setsOf(change);
  const next = setsOf(undefined);
  for (const list of LISTS) {
    for (const topic of sets?.[list] ?? []) next[list].add(topic);
    for (const topic of change.removed[list] ?? []) next[list].delete(topic);
    for (const topic of change.added[list] ?? []) next[list].add(topic);
  }
  for (const topic of change.added.topics ?? []) {
    next.unfollowed.delete(normalizeSubscriptionTopic(topic));
  }
  return next;
}

export function withoutRemoved(
  state: LedgerState | undefined,
  topics: readonly string[]
): LedgerState | undefined {
  if (state === undefined) return undefined;
  const removed = new Set(expandSubscriptionTopics(topics));
  return { ...state, topics: state.topics.filter((topic) => !removed.has(topic)) };
}

export function withoutEmptyTopics<Saved extends object>(
  saved: Saved,
  leftOut: () => void
): Saved {
  let isLeftOut = false;
  const named: Saved = JSON.parse(JSON.stringify(saved), (key, value: unknown) => {
    const isTimeOfEmpty = key === "" && typeof value === "number";
    const isListWithEmpty = Array.isArray(value) && value.includes("");
    isLeftOut ||= isTimeOfEmpty || isListWithEmpty;
    if (process.env["LEGION_CONTROL"] === "empty-file") return value;
    if (isTimeOfEmpty) return undefined;
    return isListWithEmpty ? value.filter((topic) => topic !== "") : value;
  });
  if (isLeftOut) leftOut();
  return named;
}

export function savedFollows({ records }: Pick<RecordView, "records">): SavedFollows {
  let sets: FollowSets | undefined;
  let position: ConsumerDeliverySnapshot | undefined;
  for (const { record } of records) {
    if (record?.kind === "follow-change") {
      const change = record.payload;
      sets = changed(sets, change);
      if (change.operation === "replace" && change.since !== undefined) {
        position = {
          resume: position?.resume,
          follows: { ...change.since },
          ended: change.ended && { ...change.ended },
        };
      }
    }
    if (!(process.env["LEGION_CONTROL"] === "r6-saved") && record?.kind === "removal" && record.payload.state === "taken-out") {
      for (const topic of expandSubscriptionTopics(record.payload.topics)) {
        sets?.topics.delete(topic);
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
      const since = position?.follows[topic];
      if (since !== undefined) times[topic] ??= since;
    }
    position = {
      resume,
      follows: times,
      ended: ended && { ...ended },
      drain: drain && { ...drain, owed: [...drain.owed] },
    };
  }
  return { state: sets && stateOf(sets), position };
}

function stateOf({ topics, unfollowed, unreleasedShortKeys }: FollowSets): LedgerState {
  return {
    topics: [...topics],
    ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed] }),
    ...(unreleasedShortKeys.size === 0 ? {} : { unreleasedShortKeys: [...unreleasedShortKeys] }),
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
  return Object.keys(added).length + Object.keys(removed).length === 0
    ? undefined
    : { operation: "change", added, removed };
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
