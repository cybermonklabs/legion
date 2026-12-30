import type {
  SessionListBase,
  SessionTopicGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";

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
}

export interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
  readonly holdsList?: true;
  readonly endsAsk?: number;
}

export interface NewsQueue {
  readonly news: readonly NewsEntry[];
  readonly newsCount: number;
  readonly saved: ReadonlySet<string>;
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
  { holdsList, endsAsk }: Pick<NewsEntry, "holdsList" | "endsAsk"> = {}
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
        ...(holdsList === undefined ? {} : { holdsList }),
        ...(endsAsk === undefined ? {} : { endsAsk }),
      },
    ],
  };
}

export function isAnswerBeingSaved({ news }: NewsQueue, change: string): boolean {
  return news.some((entry) => entry.news.answered.includes(change));
}

export function unsavedRemovals(
  { news, saved }: NewsQueue,
  takenOff: ReadonlyMap<string, readonly string[]>
): readonly TakenOff[] {
  const known = new Set([
    ...saved,
    ...news.flatMap((entry) => entry.news.takenOff.map(({ topic }) => topic)),
  ]);
  return [...takenOff].flatMap(([reason, topics]) =>
    topics.filter((topic) => !known.has(topic)).map((topic) => ({ topic, reason }))
  );
}
