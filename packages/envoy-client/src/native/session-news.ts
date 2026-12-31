import type {
  SessionGapId,
  SessionList,
  SessionListBase,
  SessionMailPageGap,
  SessionTopicGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ProjectRecord } from "./project-record";

export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
  readonly wasFollowed?: true;
}

export interface TakenOff {
  readonly topic: string;
  readonly reason: string;
}

/**
 * Where a list stands. `write` tells it from another one that has its number after a loss, and `cameBy` is the stay that
 * it belongs to: a list proves nothing about one of another stay, and one without it is of no stay with it.
 */
export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
  readonly write: string;
  readonly cameBy?: bigint;
}

/** What the agent has to hear of its projects. The host saves it as owed, and shows it once. */
export type SessionWord =
  /** Mail of this project can be missing in this time. */
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  /** Mail can be missing, and nobody can say of which project. Without times: of the last 72 hours. */
  | {
      readonly kind: "mail-may-be-missing";
      readonly since?: number;
      readonly until?: number;
    };

/** A loss that an answer to a list has named. `followsSlept`: the host names the topics of its record beside it, which got no mail. */
export type SessionGap = SessionMailPageGap & { readonly followsSlept?: true };

/** Where `gap` has `followsSlept`, the write of this ends `listWasAsked`, as that of `listAskIsOver` does. */
export interface SessionNews {
  readonly answered: readonly string[];
  readonly changes?: readonly TopicChange[];
  readonly list?: {
    readonly topics: readonly string[];
    readonly leavesOut: readonly SessionTopicGap[];
    readonly at: ListAt;
  };
  readonly refused: readonly SessionTopicRefusal[];
  readonly takenOff: readonly TakenOff[];
  readonly takenOn: readonly {
    readonly topic: string;
    readonly reason: "move" | "changed_elsewhere";
  }[];
  readonly gap?: SessionGap;
  readonly followsGone?: true;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: true;
  readonly listAskIsOver?: true;
  readonly projectRecord?: ProjectRecord;
  readonly notices?: readonly SessionWord[];
}

/** `holds` names what waits for this write: the question for the host's whole list, or that and every list. */
export interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
  readonly holds?: "host" | "list";
  readonly endsAsk?: number;
}

/** What the host has written of a list: only what it was told, so a topic that it heard was taken off is not in it. */
export interface SavedList {
  readonly at: ListAt;
  readonly topics: readonly string[];
  readonly leavesOut?: readonly SessionTopicGap[];
}

export interface NewsQueue {
  readonly savedList?: SavedList;
  readonly news: readonly NewsEntry[];
  readonly newsCount: number;
}

export const listAt = ({
  log_id,
  list_seq,
  write,
  came_by: cameBy,
}: SessionListBase & Pick<SessionList, "came_by">): ListAt => ({
  logId: log_id,
  listSeq: list_seq,
  write,
  ...(cameBy === undefined ? {} : { cameBy }),
});

export const listBase = ({ logId, listSeq, write }: ListAt): SessionListBase => ({
  log_id: logId,
  list_seq: listSeq,
  write,
});

export const isSameBase = (one: SessionListBase, other: SessionListBase): boolean =>
  one.log_id === other.log_id && one.list_seq === other.list_seq && one.write === other.write;

const NO_NEWS: SessionNews = { answered: [], refused: [], takenOff: [], takenOn: [] };

export function queueNews<S extends NewsQueue>(
  state: S,
  part: Partial<SessionNews>,
  { holds, endsAsk }: Pick<NewsEntry, "holds" | "endsAsk"> = {}
): S {
  const news = { ...NO_NEWS, ...part };
  const says = Object.values(news).some((value) =>
    Array.isArray(value) ? value.length > 0 : value !== undefined
  );
  if (!says) return state;
  const id = state.newsCount + 1;
  return {
    ...state,
    newsCount: id,
    news: [
      ...state.news,
      {
        id,
        news,
        ...(holds === undefined ? {} : { holds }),
        ...(endsAsk === undefined ? {} : { endsAsk }),
      },
    ],
  };
}

export function isAnswerBeingSaved({ news }: NewsQueue, change: string): boolean {
  return news.some((entry) => entry.news.answered.includes(change));
}

/** Whether the notice that the service took this topic off still waits for the host's write. */
export function isRemovalBeingSaved({ news }: NewsQueue, topic: string): boolean {
  return news.some(({ news }) => removedBy(news).has(topic));
}

export function isGapBeingSaved({ news }: NewsQueue, { gap_id }: SessionGapId): boolean {
  return news.some(({ news }) => news.gap?.gap_id === gap_id);
}

/** Whether the write of this ends the mark that the host has saved after `no_list`. */
export const endsMark = ({ gap, listAskIsOver }: SessionNews): boolean =>
  listAskIsOver === true || gap?.followsSlept === true;

/** The topics that this notice says the service took off, and not another program. */
export const removedBy = ({ takenOff }: SessionNews): ReadonlySet<string> =>
  new Set(
    takenOff.filter(({ reason }) => reason !== "changed_elsewhere").map(({ topic }) => topic)
  );

/** The topics that a waiting save tells as followed again. A list of any stay that lacks one makes that word wrong. */
export const toldOn = ({ news }: NewsQueue): ReadonlySet<string> =>
  new Set(news.flatMap((entry) => entry.news.takenOn.map(({ topic }) => topic)));

type TopicWord = Omit<TopicChange, "topic">;

export const isOfKnownTopic = ({ kind, wasFollowed }: TopicWord): boolean =>
  kind === "follow" && wasFollowed === true;

/** What the host keeps of its words on a topic after it has written this: where it hears that the topic is back, a follow is a new wish. */
export function wordsAfter(
  words: readonly TopicWord[],
  topic: string,
  news: SessionNews
): readonly TopicWord[] {
  const isRemoved = removedBy(news).has(topic);
  const left = words.filter(
    (word) => !news.answered.includes(word.id) && !(isRemoved && isOfKnownTopic(word))
  );
  return news.takenOn.some((word) => word.topic === topic)
    ? left.map(({ id, kind }) => ({ id, kind }))
    : left;
}

/** What the host knows of its topics after it has written this. */
/** Whether the mark stands once the host has written this news. */
export const isMarkedAfter = (stands: boolean, news: SessionNews): boolean =>
  news.listWasAsked ?? (stands && !endsMark(news));

export function afterSave(before: SavedList | undefined, news: SessionNews): SavedList | undefined {
  const saved = news.list ?? before;
  const removed = removedBy(news);
  return saved && withTopics(saved, (topic) => !news.followsGone && !removed.has(topic));
}

/** The same list with these of its topics alone. */
export const withTopics = <L extends SavedList>(
  list: L,
  isKept: (topic: string) => boolean
): L => ({
  ...list,
  topics: list.topics.filter(isKept),
  ...(list.leavesOut === undefined
    ? {}
    : { leavesOut: list.leavesOut.filter(({ topic }) => isKept(topic)) }),
});

/** What the host knows of its topics once it has written all that waits. */
export const listOnceSaved = ({ savedList, news }: NewsQueue): SavedList | undefined =>
  news.reduce<SavedList | undefined>((saved, entry) => afterSave(saved, entry.news), savedList);
