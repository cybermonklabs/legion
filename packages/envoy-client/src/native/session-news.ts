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
  /**
   * The host's word that an earlier follow of this topic was answered, saved with the change.
   * The `save` that names the topic in `takenOn` takes it off every follow of the topic that waits, in the host and here.
   */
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
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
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

export interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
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

export function queueNews<S extends NewsQueue>(state: S, part: Partial<SessionNews>): S {
  const news = { ...NO_NEWS, ...part };
  const says = Object.values(news).some((value) =>
    Array.isArray(value) ? value.length > 0 : value !== undefined
  );
  if (!says) return state;
  const id = state.newsCount + 1;
  return { ...state, newsCount: id, news: [...state.news, { id, news }] };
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
