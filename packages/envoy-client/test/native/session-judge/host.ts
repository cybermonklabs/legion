import type { SessionMailGap } from "@legion/contracts/envoy-native";
import type { ListAt, SessionItem, SessionNews, TopicChange } from "./types";

export interface Open {
  readonly call: number;
  readonly name: string;
  readonly item: SessionItem;
}

/** @internal What the host has on its disk, and the calls that it has not answered. `wish` is what its agent asked for
 * last, less what it heard as refused or taken off. `isAsked` stands from the ask for the whole list until that is over. */
export interface Host {
  readonly open: readonly Open[];
  readonly handled: ReadonlySet<string>;
  readonly refused: ReadonlySet<string>;
  readonly gaps: ReadonlySet<string>;
  readonly topics: readonly string[];
  readonly at?: ListAt;
  readonly changes: readonly TopicChange[];
  readonly wish: ReadonlySet<string>;
  readonly words: number;
  readonly isAsked: boolean;
}

export const EMPTY_HOST: Host = {
  open: [],
  handled: new Set(),
  refused: new Set(),
  gaps: new Set(),
  topics: [],
  changes: [],
  wish: new Set(),
  words: 0,
  isAsked: false,
};

export function gapName(gap: SessionMailGap): string {
  return ["gap", gap.kind, gap.session, gap.mailbox_id, gap.last_lost, gap.since, gap.to].join("/");
}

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
  topic: string
): { readonly host: Host; readonly change: TopicChange } {
  const kind = host.wish.has(topic) ? "unfollow" : "follow";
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

export function saves(host: Host, news: SessionNews): Host {
  let { wish } = host;
  if (host.at === undefined && news.list !== undefined) {
    for (const topic of news.list.topics) {
      const latest = host.changes.filter((word) => word.topic === topic).at(-1);
      if (latest?.kind !== "unfollow" || news.answered.includes(latest.id))
        wish = withOne(wish, topic);
    }
  }
  const isAskedAnew = (topic: string) =>
    host.changes.some(
      (word) => word.topic === topic && word.kind === "follow" && !news.answered.includes(word.id)
    );
  const isLower =
    news.list !== undefined &&
    host.at?.logId === news.list.at.logId &&
    host.at.listSeq > news.list.at.listSeq;
  const isNewer =
    news.list !== undefined &&
    host.at?.logId === news.list.at.logId &&
    host.at.listSeq < news.list.at.listSeq;
  const canBeGone = (!host.isAsked || isNewer) && !isLower;
  for (const { topic } of news.refused) if (!isAskedAnew(topic)) wish = without(wish, topic);
  for (const { topic, reason } of news.takenOff)
    if (reason !== "changed_elsewhere" || (canBeGone && !isAskedAnew(topic)))
      wish = without(wish, topic);
  for (const { topic, reason } of news.takenOn) {
    const isEnded = host.changes.some(
      (word) => word.topic === topic && word.kind === "unfollow" && !news.answered.includes(word.id)
    );
    if (reason === "move" || (!isEnded && news.list?.topics.includes(topic)))
      wish = withOne(wish, topic);
  }
  const told = new Set(news.takenOn.map(({ topic }) => topic));
  return {
    ...host,
    wish,
    isAsked: (host.isAsked || news.listWasAsked === true) && news.listAskIsOver !== true,
    ...(news.list === undefined ? {} : { topics: news.list.topics, at: news.list.at }),
    changes: [...(news.changes ?? []), ...host.changes]
      .filter(({ id }) => !news.answered.includes(id))
      .map(({ wasFollowed, ...word }) =>
        wasFollowed === true && !told.has(word.topic) ? { ...word, wasFollowed } : word
      ),
  };
}

export function wholeList(host: Host): {
  readonly host: Host;
  readonly words: readonly TopicChange[];
} {
  const words = host.topics.map(
    (topic, at): TopicChange => ({
      id: `c${host.words + at + 1}`,
      topic,
      kind: "follow",
      ...markOf(host, topic),
    })
  );
  return {
    words,
    host: {
      ...host,
      isAsked: host.isAsked,
      words: host.words + words.length,
      changes: [...words, ...host.changes],
    },
  };
}
