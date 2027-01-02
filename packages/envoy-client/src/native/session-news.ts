import type {
  SessionGapId,
  SessionList,
  SessionListBase,
  SessionMailPageGap,
  SessionTopicGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ProjectRecord } from "./project-record";
import type { LeftOutSessions, ReplacedAnswer } from "./replaced-names";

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
  readonly write: string;
  readonly cameBy?: bigint;
  /** Topics that came into the list before the service said whether the old path had them, so the agent has not heard of them yet. */
  readonly untold?: readonly string[] | undefined;
}

export type SessionWord =
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  | {
      readonly kind: "mail-may-be-missing";
      readonly since?: number;
      readonly until?: number;
    };

export type SessionGap = SessionMailPageGap & { readonly followsSlept?: true };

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
  /** Whether Envoy knew a list of this session, or the end of one, from before this start. */
  readonly knewList?: boolean;
  readonly listAskIsOver?: true;
  readonly projectRecord?: ProjectRecord;
  readonly notices?: readonly SessionWord[];
  /** What became of the mail of sessions that this one replaced, each where it differs from what the host gave at the start. */
  readonly replaced?: readonly ReplacedAnswer[];
  /** Comes once for each new count or time in one run of the library. */
  readonly leftOut?: LeftOutSessions;
}

export interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
  readonly holds?: "host" | "list" | undefined;
  readonly endsAsk?: number | undefined;
}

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

export function isRemovalBeingSaved({ news }: NewsQueue, topic: string): boolean {
  return news.some(({ news }) => removedBy(news).has(topic));
}

export function isGapBeingSaved({ news }: NewsQueue, { gap_id }: SessionGapId): boolean {
  return news.some(({ news }) => news.gap?.gap_id === gap_id);
}

export const endsMark = ({ gap, listAskIsOver }: SessionNews): boolean =>
  listAskIsOver === true || gap?.followsSlept === true;

export const removedBy = ({ takenOff }: Pick<SessionNews, "takenOff">): ReadonlySet<string> =>
  new Set(
    takenOff.filter(({ reason }) => reason !== "changed_elsewhere").map(({ topic }) => topic)
  );

export const toldOn = ({ news }: NewsQueue): ReadonlySet<string> =>
  new Set(news.flatMap((entry) => entry.news.takenOn.map(({ topic }) => topic)));

type TopicWord = Omit<TopicChange, "topic">;

export const isOfKnownTopic = ({ kind, wasFollowed }: TopicWord): boolean =>
  kind === "follow" && wasFollowed === true;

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

export const isMarkedAfter = (stands: boolean, news: SessionNews): boolean =>
  news.listWasAsked ?? (stands && !endsMark(news));

export function afterSave(
  before: SavedList | undefined,
  news: Pick<SessionNews, "followsGone" | "list" | "takenOff">
): SavedList | undefined {
  const saved = news.list ?? before;
  const removed = removedBy(news);
  return saved && withTopics(saved, (topic) => !news.followsGone && !removed.has(topic));
}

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

export const listOnceSaved = ({ savedList, news }: NewsQueue): SavedList | undefined =>
  news.reduce<SavedList | undefined>((saved, entry) => afterSave(saved, entry.news), savedList);
