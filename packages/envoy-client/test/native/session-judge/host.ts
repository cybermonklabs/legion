import type { SessionGapId } from "@legion/contracts/envoy-native";
import type { ListAt, SessionItem, SessionNews, TopicChange } from "./types";

export interface Open {
  readonly call: number;
  readonly name: string;
  readonly item: SessionItem;
}

export const ELSEWHERE = "changed_elsewhere";

/** @internal What the host has on its disk, and the calls that it has not answered. `wish` is what its agent asked for
 * last, less what it heard as refused or taken off. `isAsked` stands from the ask for the whole list until that is over,
 * `knowsNoList` from the word that it does not know its list until it saves the next one, and `isGone` from the save that its
 * follows are gone. */
export interface Host {
  readonly open: readonly Open[];
  readonly handled: ReadonlySet<string>;
  readonly refused: ReadonlySet<string>;
  /** @internal The delivery modes that it takes. */
  readonly modes: readonly string[];
  readonly gaps: ReadonlySet<string>;
  /** @internal The mailboxes of which it has saved a gap. */
  readonly gapStores: ReadonlySet<string>;
  readonly projectRecord?: string;
  readonly pathChangeSaved?: string;
  readonly topics: readonly string[];
  readonly at?: ListAt;
  readonly changes: readonly TopicChange[];
  readonly wish: ReadonlySet<string>;
  readonly words: number;
  readonly isAsked: boolean;
  readonly knowsNoList: boolean;
  readonly isGone: boolean;
}

export const EMPTY_HOST: Host = {
  open: [],
  handled: new Set(),
  refused: new Set(),
  modes: ["steer"],
  gaps: new Set(),
  gapStores: new Set(),
  topics: [],
  changes: [],
  wish: new Set(),
  words: 0,
  isAsked: false,
  knowsNoList: false,
  isGone: false,
};

export const gapName = ({ gap_id, session }: SessionGapId): string => `gap/${session}/${gap_id}`;

export function nameOf(item: SessionItem): string {
  if (item.kind === "gap") return gapName(item.gap);
  return item.kind === "message" ? item.mail.message_id : item.messageId;
}

export const withOne = (names: ReadonlySet<string>, name: string): ReadonlySet<string> =>
  new Set([...names, name]);

export const without = (names: ReadonlySet<string>, name: string): ReadonlySet<string> =>
  new Set([...names].filter((other) => other !== name));

/** @internal The host's proof that a follow of the topic had its answer before: a waiting follow hands its mark on, a
 * waiting end has none, and with nothing waiting the saved list says it. */
function markOf(host: Host, topic: string): { readonly wasFollowed?: true } {
  const waiting = host.changes.filter((word) => word.topic === topic).at(-1);
  const isMarked =
    waiting === undefined
      ? host.topics.includes(topic)
      : waiting.kind === "follow" && waiting.wasFollowed === true;
  return isMarked ? { wasFollowed: true } : {};
}

export function asks(
  host: Host,
  topic: string,
  kind: TopicChange["kind"] = host.wish.has(topic) ? "unfollow" : "follow"
): { readonly host: Host; readonly change: TopicChange } {
  const words = host.words + 1;
  const change: TopicChange = {
    id: `c${words}`,
    topic,
    kind,
    ...(kind === "follow" ? markOf(host, topic) : {}),
  };
  const wish = kind === "follow" ? withOne(host.wish, topic) : without(host.wish, topic);
  return { host: { ...host, words, wish, changes: [...host.changes, change] }, change };
}

export const removedBy = ({ takenOff }: Pick<SessionNews, "takenOff">): ReadonlySet<string> =>
  new Set(takenOff.flatMap(({ topic, reason }) => (reason === ELSEWHERE ? [] : [topic])));

/** @internal Whether the write of this news ends the mark of the ask for the whole list. */
export const endsMark = ({ gap, listAskIsOver }: SessionNews): boolean =>
  listAskIsOver === true || gap?.followsSlept === true;

export const newestOf = (
  changes: readonly TopicChange[]
): ReadonlyMap<string, TopicChange["kind"]> =>
  new Map(changes.map(({ topic, kind }) => [topic, kind]));

/** @internal A removal by the service ends the waiting follows of what was followed before, and a list that the news brings
 * is saved as it comes. A topic that the host alone had is no loss of its wish where the list `isAddedBack`. */
export function saves(host: Host, news: SessionNews, isAddedBack = false): Host {
  const removed = removedBy(news);
  const told = new Set(news.takenOn.map(({ topic }) => topic));
  const changes = [...(news.changes ?? []), ...host.changes]
    .filter(
      ({ id, topic, kind, wasFollowed }) =>
        !news.answered.includes(id) &&
        !(kind === "follow" && wasFollowed === true && removed.has(topic))
    )
    .map(({ wasFollowed, ...word }) =>
      wasFollowed === true && !told.has(word.topic) ? { ...word, wasFollowed } : word
    );
  const topics =
    news.list?.topics ??
    (news.followsGone ? [] : host.topics.filter((topic) => !removed.has(topic)));
  return {
    ...host,
    wish: wishAfter(host, news, changes, host.knowsNoList || !isAddedBack),
    topics,
    changes,
    isAsked: (host.isAsked || news.listWasAsked === true) && !endsMark(news),
    knowsNoList: host.knowsNoList && news.list === undefined,
    isGone: news.followsGone === true || (host.isGone && news.list === undefined),
    ...(news.list === undefined ? {} : { at: news.list.at }),
    ...(news.gap === undefined
      ? {}
      : {
          gaps: withOne(host.gaps, gapName(news.gap)),
          gapStores: withOne(host.gapStores, news.gap.mailbox_id),
        }),
    ...(news.projectRecord === undefined ? {} : { projectRecord: news.projectRecord }),
    ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
  };
}

function wishAfter(
  host: Host,
  news: SessionNews,
  changes: readonly TopicChange[],
  canBeGone: boolean
): ReadonlySet<string> {
  const waits = newestOf(changes);
  if (news.followsGone)
    return new Set([...waits].flatMap(([topic, kind]) => (kind === "follow" ? [topic] : [])));
  const isOfOtherStay = news.list !== undefined && host.at?.cameBy !== news.list.at.cameBy;
  let { wish } = host;
  if (host.at !== undefined && isOfOtherStay)
    wish = new Set([...waits].flatMap(([topic, kind]) => (kind === "follow" ? [topic] : [])));
  if (news.list !== undefined && (host.at === undefined || isOfOtherStay)) {
    for (const topic of news.list.topics) {
      const latest = host.changes.filter((word) => word.topic === topic).at(-1);
      if (latest?.kind !== "unfollow" || news.answered.includes(latest.id))
        wish = withOne(wish, topic);
    }
  }
  const isAskedAnew = (topic: string) =>
    changes.some((word) => word.topic === topic && word.kind === "follow");
  for (const { topic } of news.refused) if (!isAskedAnew(topic)) wish = without(wish, topic);
  for (const { topic, reason } of news.takenOff)
    if (reason === ELSEWHERE ? canBeGone && !isAskedAnew(topic) : waits.get(topic) !== "follow")
      wish = without(wish, topic);
  for (const { topic, reason } of news.takenOn) {
    const isEnded = changes.some((word) => word.topic === topic && word.kind === "unfollow");
    if (reason === "move" || (!isEnded && news.list?.topics.includes(topic)))
      wish = withOne(wish, topic);
  }
  return wish;
}

/** @internal The topics that the host follows or wishes. One that waits already is given under the id that it has. */
export function wholeList(host: Host): {
  readonly host: Host;
  readonly words: readonly TopicChange[];
} {
  const waits = new Map(host.changes.map((word) => [word.topic, word]));
  const made = host.topics
    .filter((topic) => !waits.has(topic))
    .map(
      (topic, at): TopicChange => ({
        id: `c${host.words + at + 1}`,
        topic,
        kind: "follow",
        ...markOf(host, topic),
      })
    );
  return {
    words: [...made, ...[...waits.values()].filter(({ kind }) => kind === "follow")],
    host: {
      ...host,
      words: host.words + made.length,
      changes: [...made, ...host.changes],
      knowsNoList: false,
    },
  };
}

export function forgetsList(host: Host): Host {
  const waits = newestOf(host.changes);
  const wish = new Set(host.topics.filter((topic) => waits.get(topic) !== "unfollow"));
  for (const [topic, kind] of waits) if (kind === "follow") wish.add(topic);
  return { ...host, wish, knowsNoList: true };
}
