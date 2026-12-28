import { normalizeSubscriptionTopic } from "@legion/contracts";
import type { ConsumerDeliverySnapshot } from "../consumer-delivery";
import type { LedgerState } from "../delivery-ledger";
import type { FollowLists, FollowPayload, HostRecordPayloads, RecordView } from "./records";

const UNBOUND_STREAM = "legacy-unbound";

const LISTS = ["topics", "unfollowed", "unreleasedShortKeys"] as const;

type FollowSets = Readonly<Record<(typeof LISTS)[number], Set<string>>>;

/** What the records say of a session's follows: `state` is for its ledger, `position` for its relay consumer. */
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

/**
 * Folds the follow and position records of one session, which several of its processes can have
 * written. A position holds only the times that its own process knows, so a topic that the session
 * still follows keeps its earlier time where a later position does not name it. A topic that was left
 * keeps its time until a position comes: a start finds by it a topic whose end was never saved. A topic
 * that no position named has no time, so nothing it is owed counts as too old.
 */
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

/** What one process changed in its follows since it last saved them, or nothing where they are the same. */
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
