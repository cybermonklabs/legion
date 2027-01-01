import type { SessionList } from "@legion/contracts/envoy-native";
import type { TakenOff } from "./session-news";

export type NamedList = Pick<SessionList, "log_id"> & { readonly list_seq: bigint | null };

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

export interface NewsMoment {
  readonly savedNews: number;
  readonly call?: number;
}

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

export const isNamedByOther = (removal: ToldRemoval | undefined, list: NamedList): boolean =>
  removal !== undefined &&
  (removal.list.log_id !== list.log_id || removal.list.list_seq !== list.list_seq);

const isOlder = (one: NamedList, other: NamedList): boolean =>
  one.log_id === other.log_id &&
  one.list_seq !== null &&
  other.list_seq !== null &&
  one.list_seq < other.list_seq;
