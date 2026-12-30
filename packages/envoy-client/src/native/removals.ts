import type { SessionList } from "@legion/contracts/envoy-native";
import type { TakenOff } from "./session-news";

export type NamedList = Pick<SessionList, "log_id"> & { readonly list_seq: bigint | null };

/**
 * A topic that the service took off, by the queued notice that tells it, the newest list that named it, and how many
 * tries of a list had gone out when the last answer that names it came.
 */
export interface ToldRemoval {
  readonly notice: number;
  readonly list: NamedList;
  readonly calls: number;
}

export type ToldRemovals = ReadonlyMap<string, ToldRemoval>;

type TopicsByReason = SessionList["taken_off"];

export function newRemovals(told: ToldRemovals, takenOff: TopicsByReason): readonly TakenOff[] {
  return [...takenOff].flatMap(([reason, topics]) =>
    topics.filter((topic) => !told.has(topic)).map((topic) => ({ topic, reason }))
  );
}

/** The newest notice that the host had saved when a call went out, and the number of that call where it is a list's. */
export interface NewsMoment {
  readonly savedNews: number;
  readonly call?: number;
}

/**
 * The removals that stay told after an answer. Those that it names stay, and one whose topic an open try adds stays as
 * it is, since the answer to that try decides. Where its list has the topic, a removal stays unless that list is newer:
 * by a higher number of the same log, or because its try went out after the last answer that named the removal had come.
 * Where its list lacks the topic, a removal stays only if its notice was saved after the call had gone out. A stored
 * answer to a try that itself added the topic ends each, whatever became of the topic there and whatever the log is
 * called: the service took the removal away with it.
 */
export function stillTold(
  {
    told,
    calls,
    trying,
  }: {
    readonly told: ToldRemovals;
    readonly calls: number;
    readonly trying: ReadonlySet<string>;
  },
  word: NamedList & Pick<SessionList, "taken_off"> & { readonly topics?: readonly string[] },
  { savedNews, call = 0 }: NewsMoment,
  added: readonly string[] = []
): ToldRemovals {
  const { log_id, list_seq, taken_off, topics = [] } = word;
  const named = new Set([...taken_off.values()].flat());
  const next = new Map<string, ToldRemoval>();
  for (const [topic, removal] of told) {
    if (added.includes(topic)) continue;
    if (named.has(topic) && trying.has(topic)) next.set(topic, removal);
    else if (named.has(topic))
      next.set(topic, {
        ...removal,
        calls,
        ...(list_seq === null || isOlder(word, removal.list) ? {} : { list: { log_id, list_seq } }),
      });
    else {
      const isNewer = call > removal.calls || isOlder(removal.list, word);
      if (topics.includes(topic) ? !isNewer : savedNews < removal.notice) next.set(topic, removal);
    }
  }
  return next;
}

/** Whether a removal that stays told after this list was named last by another one, so the service waits for `saved` still. */
export const isNamedByOther = (removal: ToldRemoval | undefined, list: NamedList): boolean =>
  removal !== undefined &&
  (removal.list.log_id !== list.log_id || removal.list.list_seq !== list.list_seq);

const isOlder = (one: NamedList, other: NamedList): boolean =>
  one.log_id === other.log_id &&
  one.list_seq !== null &&
  other.list_seq !== null &&
  one.list_seq < other.list_seq;
