import type {
  SessionListBase,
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

export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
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

/** What the host knows of its topics: the list that it has written, or that none is left where it had written no list. */
export type KnownList = SavedList | { readonly at?: undefined; readonly topics: readonly never[] };

export interface NewsQueue {
  readonly savedList?: KnownList;
  readonly news: readonly NewsEntry[];
  readonly newsCount: number;
}

export const listAt = ({ log_id, list_seq }: SessionListBase): ListAt => ({
  logId: log_id,
  listSeq: list_seq,
});

export const listBase = ({ logId, listSeq }: ListAt): SessionListBase => ({
  log_id: logId,
  list_seq: listSeq,
});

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

/** Whether a notice of the service about this topic, a move or a removal, still waits for the host's write. */
export function isNoticeBeingSaved({ news }: NewsQueue, topic: string): boolean {
  return news.some(({ news }) => removedBy(news).has(topic) || movedBy(news).includes(topic));
}

/** The topics that this notice says the service added after a move. */
export const movedBy = ({ takenOn }: SessionNews): readonly string[] =>
  takenOn.filter(({ reason }) => reason === "move").map(({ topic }) => topic);

/** The topics that this notice says the service took off, and not another program. */
export const removedBy = ({ takenOff }: SessionNews): ReadonlySet<string> =>
  new Set(
    takenOff.filter(({ reason }) => reason !== "changed_elsewhere").map(({ topic }) => topic)
  );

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
export function afterSave(before: KnownList | undefined, news: SessionNews): KnownList | undefined {
  const saved = news.list ?? before;
  if (news.followsGone)
    return saved?.at === undefined ? { topics: [] } : withTopics(saved, () => false);
  const removed = removedBy(news);
  if (saved?.at === undefined || removed.size === 0) return saved;
  return withTopics(saved, (topic) => !removed.has(topic));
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
export const listOnceSaved = ({ savedList, news }: NewsQueue): KnownList | undefined =>
  news.reduce<KnownList | undefined>((saved, entry) => afterSave(saved, entry.news), savedList);
