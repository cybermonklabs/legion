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

/** `holds` names what waits for this write: the question for the host's whole list, or that and every list. */
export interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
  readonly holds?: "host" | "list";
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

/** The topics that this notice says the service took off, and not another program. */
export const removedBy = ({ takenOff }: SessionNews): ReadonlySet<string> =>
  new Set(
    takenOff.filter(({ reason }) => reason !== "changed_elsewhere").map(({ topic }) => topic)
  );
