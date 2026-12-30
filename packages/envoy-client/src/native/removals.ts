import type { SessionList } from "@legion/contracts/envoy-native";
import type { TakenOff } from "./session-news";

export type NamedList = Pick<SessionList, "log_id"> & { readonly list_seq: bigint | null };

/** A topic that the service took off, by the queued notice that tells it and the list that named it. */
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
 * call had gone out. A list with the topic ends such a one too, since the topic was followed again: a newer one, or
 * the one that was stored for a call that itself added the topic, whatever its log is called.
 */
export function stillTold(
  told: ToldRemovals,
  takenOff: TopicsByReason,
  savedNews: number,
  list?: SessionList,
  added: readonly string[] = []
): ToldRemovals {
  const named = new Set([...takenOff.values()].flat());
  return new Map(
    [...told].filter(
      ([topic, removal]) =>
        named.has(topic) ||
        (savedNews < removal.notice &&
          !(list?.topics.includes(topic) && (added.includes(topic) || isNewer(list, removal.list))))
    )
  );
}

function isNewer(list: SessionList, { log_id, list_seq }: NamedList): boolean {
  return list.log_id === log_id && list_seq !== null && list.list_seq > list_seq;
}
