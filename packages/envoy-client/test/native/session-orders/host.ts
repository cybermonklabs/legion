import type { SessionMailGap } from "@legion/contracts/envoy-native";
import type { SessionItem } from "../../../src/native/session";
import type { ListAt, SessionNews, TopicChange } from "../../../src/native/session-news";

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

export function asks(
  host: Host,
  topic: string
): { readonly host: Host; readonly change: TopicChange } {
  const kind = host.wish.has(topic) ? "unfollow" : "follow";
  const words = host.words + 1;
  const change: TopicChange = { id: `c${words}`, topic, kind };
  const wish = kind === "follow" ? withOne(host.wish, topic) : without(host.wish, topic);
  return { host: { ...host, words, wish, changes: [...host.changes, change] }, change };
}

/** @internal A topic leaves the wish with the service's word on it, unless the host has asked for it anew since. What is
 * gone without a reason leaves it only where the library may add nothing: while the host was not asked for its list, and
 * not where the same log has a lower number. */
export function saves(host: Host, news: SessionNews): Host {
  let { wish } = host;
  const isAskedAnew = (topic: string) =>
    host.changes.some(
      (word) => word.topic === topic && word.kind === "follow" && !news.answered.includes(word.id)
    );
  const isLower =
    news.list !== undefined &&
    host.at?.logId === news.list.at.logId &&
    host.at.listSeq > news.list.at.listSeq;
  const canBeGone = !host.isAsked && !isLower;
  for (const { topic } of news.refused) if (!isAskedAnew(topic)) wish = without(wish, topic);
  for (const { topic, reason } of news.takenOff)
    if (reason !== "changed_elsewhere" || (canBeGone && !isAskedAnew(topic)))
      wish = without(wish, topic);
  for (const { topic, reason } of news.takenOn) if (reason === "move") wish = withOne(wish, topic);
  return {
    ...host,
    wish,
    isAsked: (host.isAsked || news.listWasAsked === true) && news.listAskIsOver !== true,
    ...(news.list === undefined ? {} : { topics: news.list.topics, at: news.list.at }),
    changes: [...(news.changes ?? []), ...host.changes].filter(
      ({ id }) => !news.answered.includes(id)
    ),
  };
}

export function wholeList(host: Host): {
  readonly host: Host;
  readonly words: readonly TopicChange[];
} {
  const words = host.topics.map(
    (topic, at): TopicChange => ({ id: `c${host.words + at + 1}`, topic, kind: "follow" })
  );
  return {
    words,
    host: {
      ...host,
      isAsked: host.at !== undefined,
      words: host.words + words.length,
      changes: [...words, ...host.changes],
    },
  };
}
