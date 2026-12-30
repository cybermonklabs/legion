import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { HostWord, SavedList, SessionItem, SessionNews, TopicChange } from "./client";
import { latest, ms } from "./clock";
import type { Message } from "./stores";

/** What the host has on its disk. It outlives each program. */
export interface HostRecord {
  readonly done: Map<string, "handled" | "never">;
  readonly gapsSaved: Set<string>;
  readonly wordsSaved: Set<string>;
  readonly putOffOnce: Set<string>;
  savedList: SavedList | undefined;
  changes: TopicChange[];
  follows: Set<string>;
  listWasAsked: boolean;
  isNew: boolean;
  projectRecord: string | undefined;
  pathChangeSaved: string | undefined;
  listConfirmedAt: number;
  knowsTopics: boolean;
  changesMade: number;
}

export function newHost(now: number, isNew: boolean): HostRecord {
  return {
    done: new Map(),
    gapsSaved: new Set(),
    wordsSaved: new Set(),
    putOffOnce: new Set(),
    savedList: undefined,
    changes: [],
    follows: new Set(),
    listWasAsked: false,
    isNew,
    projectRecord: undefined,
    pathChangeSaved: undefined,
    listConfirmedAt: now,
    knowsTopics: true,
    changesMade: 0,
  };
}

export function gapKey(gap: SessionMailPageGap): string {
  const { kind, session, mailbox_id, last_lost, since, to } = gap;
  return [kind, session, mailbox_id, last_lost ?? "none", since, to ?? "none"].join(" ");
}

/** One name for one item, whichever copy or page brought it. */
export function itemKey(item: SessionItem): string {
  switch (item.kind) {
    case "message":
      return item.mail.message_id;
    case "unreadable":
      return item.messageId;
    case "gap":
      return gapKey(item.gap);
  }
}

/** How the host answers an item that it gets now, and after which time. */
export function hostWordFor(
  record: HostRecord,
  item: SessionItem,
  message: Message | undefined,
  hostTakes: number,
  now: number
): { readonly word: HostWord; readonly takes: number } {
  const takes = ms(hostTakes);
  if (item.kind !== "message" || message === undefined) return { word: "handled", takes };
  const done = record.done.get(message.messageId);
  if (done !== undefined) return { word: done, takes };
  const own = ms(message.hostTakes);
  const isFirst = !record.putOffOnce.has(message.messageId);
  switch (message.kind) {
    case "slow":
      return { word: "handled", takes: own };
    case "never":
      return { word: "never", takes };
    case "off_once":
      return { word: isFirst ? "not-now" : "handled", takes };
    case "off_late":
      return isFirst ? { word: "not-now", takes: own } : { word: "handled", takes };
    case "never_ready":
      return { word: now < message.storedAt + own ? "not-now" : "handled", takes };
    default:
      return { word: "handled", takes };
  }
}

export function keepWord(record: HostRecord, item: SessionItem, word: HostWord): void {
  const key = itemKey(item);
  if (word === "not-now") {
    record.putOffOnce.add(key);
    return;
  }
  switch (item.kind) {
    case "message":
      record.done.set(key, word);
      return;
    case "unreadable":
      record.wordsSaved.add(key);
      return;
    case "gap":
      record.gapsSaved.add(key);
      return;
  }
}

/** The host saves a wish of its agent. A mark stands only beside a topic whose follow was once answered. */
export function wish(
  record: HostRecord,
  topic: string,
  kind: TopicChange["kind"],
  wasFollowed?: boolean
): TopicChange {
  record.changesMade += 1;
  const before = latest(record.changes, (change) => change.topic === topic);
  const inherits = before === undefined ? record.follows.has(topic) : before.wasFollowed === true;
  const isMarked = kind === "follow" && (wasFollowed ?? inherits);
  const change: TopicChange = {
    id: `change-${record.changesMade}`,
    topic,
    kind,
    ...(isMarked ? { wasFollowed: true as const } : {}),
  };
  record.changes.push(change);
  return change;
}

/** The host's topics, each with a change that waits, in the order in which it follows them. */
export function wholeListOf(record: HostRecord): readonly TopicChange[] | "not-known" {
  if (!record.knowsTopics) return "not-known";
  const wanted = new Set(record.follows);
  for (const { topic, kind } of record.changes) {
    if (kind === "follow") wanted.add(topic);
    else wanted.delete(topic);
  }
  return [...wanted].map(
    (topic) =>
      latest(record.changes, (change) => change.topic === topic) ?? wish(record, topic, "follow")
  );
}

/** One write of the host. The same news a second time would change nothing. */
export function writeNews(record: HostRecord, news: SessionNews): void {
  const refused = new Set(news.refused.map(({ topic }) => topic));
  for (const change of record.changes) {
    if (!news.answered.includes(change.id)) continue;
    if (change.kind === "unfollow" || refused.has(change.topic))
      record.follows.delete(change.topic);
    else record.follows.add(change.topic);
  }
  record.changes = record.changes.filter(({ id }) => !news.answered.includes(id));
  for (const { topic } of news.refused) record.follows.delete(topic);
  if (news.followsGone) {
    record.follows.clear();
    if (record.savedList !== undefined) record.savedList = { ...record.savedList, topics: [] };
  }
  if (news.list !== undefined) {
    record.savedList = { at: news.list.at, topics: news.list.topics };
    record.isNew = false;
  }
  if (news.changes !== undefined) record.changes = [...news.changes, ...record.changes];
  for (const { topic, reason } of news.takenOff) {
    record.follows.delete(topic);
    if (reason === "changed_elsewhere") continue;
    record.changes = record.changes.filter(
      (change) => change.topic !== topic || change.kind !== "follow" || !change.wasFollowed
    );
    const saved = record.savedList;
    if (saved !== undefined) {
      record.savedList = { ...saved, topics: saved.topics.filter((other) => other !== topic) };
    }
  }
  for (const { topic } of news.takenOn) {
    record.follows.add(topic);
    record.changes = record.changes.map((change) => {
      if (change.topic !== topic || change.kind !== "follow") return change;
      const { wasFollowed: _, ...unmarked } = change;
      return unmarked;
    });
  }
  if (news.listWasAsked) record.listWasAsked = true;
  if (news.listAskIsOver) record.listWasAsked = false;
  if (news.pathChangeSaved !== undefined) record.pathChangeSaved = news.pathChangeSaved;
  if (news.projectRecord !== undefined) record.projectRecord = news.projectRecord;
}
