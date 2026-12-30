import type { SessionList } from "@legion/contracts/envoy-native";
import type { TakenOff } from "./session-news";

export type NamedList = Pick<SessionList, "log_id"> & { readonly list_seq: bigint | null };

/** A topic that the service took off, by the queued notice that tells it and the newest list that named it. */
export interface ToldRemoval {
  readonly notice: number;
  readonly list: NamedList;
}

export type ToldRemovals = ReadonlyMap<string, ToldRemoval>;

type TopicsByReason = SessionList["taken_off"];

export function newRemovals(told: ToldRemovals, takenOff: TopicsByReason): readonly TakenOff[] {
  return [...takenOff].flatMap(([reason, topics]) =>
    topics.filter((topic) => !told.has(topic)).map((topic) => ({ topic, reason }))
  );
}

/**
 * The removals that stay told after an answer: those that it names, and those whose notice was saved only after its
 * call had gone out, unless a newer list has the topic again. A stored answer to a try that itself added the topic ends
 * each, whatever became of the topic there and whatever the log is called: the service took the removal away with it.
 */
export function stillTold(
  told: ToldRemovals,
  word: NamedList & Pick<SessionList, "taken_off"> & { readonly topics?: readonly string[] },
  savedNews: number,
  added: readonly string[] = []
): ToldRemovals {
  const { log_id, list_seq, taken_off, topics = [] } = word;
  const named = new Set([...taken_off.values()].flat());
  const next = new Map<string, ToldRemoval>();
  for (const [topic, removal] of told) {
    if (added.includes(topic)) continue;
    if (named.has(topic))
      next.set(
        topic,
        list_seq === null || isOlder(word, removal.list)
          ? removal
          : { ...removal, list: { log_id, list_seq } }
      );
    else if (savedNews < removal.notice && !(topics.includes(topic) && isOlder(removal.list, word)))
      next.set(topic, removal);
  }
  return next;
}

const isOlder = (one: NamedList, other: NamedList): boolean =>
  one.log_id === other.log_id &&
  one.list_seq !== null &&
  other.list_seq !== null &&
  one.list_seq < other.list_seq;
