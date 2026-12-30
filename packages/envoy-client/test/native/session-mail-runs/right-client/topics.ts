import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { ListAt, SessionNews, SessionWord, TopicChange } from "../client";
import { nowOf } from "./lanes";
import { waiting } from "./new-client";
import { newsOf, saveLater } from "./saves";
import type { Client, Waiting } from "./state";

const ELSEWHERE = "changed_elsewhere";
export const OTHERS = "*";

type Refused = SessionNews["refused"];
type Moved = readonly { readonly topic: string; readonly reason: string }[];

/** What a try of `list` carried, as far as its answer needs to know. */
export interface Carried {
  readonly isWhole: boolean;
  readonly isStart: boolean;
  readonly base: ListAt | undefined;
  readonly topics: ReadonlySet<string>;
  readonly ids: ReadonlySet<string>;
  readonly added: ReadonlySet<string>;
  readonly words: ReadonlySet<string>;
  readonly at: number;
}

export function isNewerList(a: ListAt | undefined, b: ListAt | undefined): boolean {
  if (a === undefined) return false;
  return b === undefined || (a.logId === b.logId && a.listSeq > b.listSeq);
}

function atOf(list: SessionList): ListAt {
  return { logId: list.log_id, listSeq: list.list_seq };
}

export function reasonsOf(takenOff: ReadonlyMap<string, readonly string[]>): Map<string, string> {
  return new Map(
    [...takenOff].flatMap(([reason, topics]) => topics.map((topic) => [topic, reason]))
  );
}

function isFollow({ change }: Waiting): boolean {
  return change.kind === "follow";
}

/** Tells of each removal that the service names for the first time, and ends what the host follows of it. */
export function hearRemovals(
  client: Client,
  named: ReadonlyMap<string, string>,
  at: ListAt | undefined,
  sentAt: number
): { readonly takenOff: Moved; readonly answered: string[] } {
  const { list, flaw } = client;
  const takenOff: Moved[number][] = [];
  const answered: string[] = [];
  for (const [topic, reason] of named) {
    if (flaw === "is silent about a taken-off topic") continue;
    if (list.removals.has(topic) && flaw !== "tells a taken-off topic at each heartbeat") continue;
    takenOff.push({ topic, reason });
    list.removals.set(topic, { at, savedAt: undefined });
    for (const one of list.changes) {
      if (one.change.topic !== topic || !isFollow(one) || !one.change.wasFollowed) continue;
      one.isSettled = true;
      answered.push(one.change.id);
    }
  }
  for (const [topic, { savedAt }] of list.removals) {
    if (!named.has(topic) && savedAt !== undefined && sentAt >= savedAt)
      list.removals.delete(topic);
  }
  return { takenOff, answered };
}

/** Once the host has saved the word on a removal, the topic is gone here too, and the service hears so. */
export function removalsSaved(client: Client, takenOff: Moved): void {
  const { list } = client;
  for (const { topic, reason } of takenOff) {
    if (reason === ELSEWHERE) continue;
    const removal = list.removals.get(topic);
    if (removal !== undefined) {
      removal.savedAt = nowOf(client);
      list.words.add(topic);
    }
    list.changes = list.changes.filter(
      (one) => one.change.topic !== topic || !isFollow(one) || !one.change.wasFollowed
    );
  }
}

function forgetAnswered(client: Client, news: SessionNews): void {
  const { list } = client;
  list.changes = list.changes.filter(({ change }) => !news.answered.includes(change.id));
  if (news.takenOn.length === 0) return;
  list.changes = list.changes.map((one) => {
    const { wasFollowed, ...change } = one.change;
    const isTold = news.takenOn.some(({ topic }) => topic === change.topic);
    return wasFollowed && isTold && change.kind === "follow" ? { ...one, change } : one;
  });
}

function settledBy(
  client: Client,
  carried: Carried,
  later: ReadonlySet<string>
): readonly Waiting[] {
  const { changes } = client.list;
  return changes.filter((one, i) => {
    const { topic, id } = one.change;
    if (one.isSettled || later.has(topic)) return false;
    if (carried.isWhole) return isFollow(one) && carried.added.has(topic) && carried.ids.has(id);
    if (client.flaw === "ends the newer wish with the older answer")
      return carried.topics.has(topic);
    return changes
      .slice(i)
      .some(({ change }) => change.topic === topic && carried.ids.has(change.id));
  });
}

interface Taken {
  readonly list: SessionList;
  readonly isStored: boolean;
  readonly refused: Refused;
  readonly later: ReadonlySet<string>;
  readonly laterMs: number;
  readonly pathChangeSaved: string | undefined;
}

export function takenFrom(
  result: Extract<SessionListResult, { readonly status: "stored" | "changed" }>
): Taken {
  if (result.status === "changed") {
    const none = { refused: [], later: new Set<string>(), laterMs: 0, pathChangeSaved: undefined };
    return { list: result.list, isStored: false, ...none };
  }
  return {
    list: result.list,
    isStored: true,
    refused: result.refused,
    later: new Set(result.later?.topics),
    laterMs: result.later?.retry_after_ms ?? 0,
    pathChangeSaved: result.path_change_saved,
  };
}

function ownIdOf(list: SessionList, topic: string): string {
  return `${list.list_id} ${topic}`;
}

/**
 * Takes a list in: compares it with what the host will have saved, settles what the answer settles, and leaves all that
 * the host has to know in one save. `restored` are the topics that the host alone has.
 */
export function takeIn(
  client: Client,
  taken: Taken,
  carried: Carried,
  restored: readonly TopicChange[],
  notices: readonly SessionWord[]
): void {
  const { list } = client;
  const { list: got, later, refused } = taken;
  const at = atOf(got);
  const held = new Set(got.topics);
  if (taken.isStored)
    for (const topic of carried.added) if (held.has(topic)) list.removals.delete(topic);
  for (const [topic, removal] of list.removals) {
    if (held.has(topic) && isNewerList(at, removal.at)) list.removals.delete(topic);
  }
  const named = reasonsOf(got.taken_off);
  const removed = hearRemovals(client, named, at, carried.at);
  const topics = got.topics.filter((topic) => !list.removals.has(topic));
  const settled = taken.isStored ? settledBy(client, carried, later) : [];
  const strikes = client.flaw === "strikes the change at any answer";
  const struck = strikes
    ? list.changes.filter(({ change }) => carried.ids.has(change.id))
    : settled;
  for (const one of struck) one.isSettled = true;
  const made = [...later]
    .filter((topic) => !list.changes.some((one) => one.change.topic === topic && !one.isSettled))
    .map((topic): TopicChange => ({ id: ownIdOf(got, topic), topic, kind: "follow" }));
  const now = nowOf(client);
  const own = made.map((change) => waiting(change, now));
  list.changes = [...own, ...list.changes];
  if (taken.isStored) for (const topic of carried.added) list.laterUntil.delete(topic);
  for (const topic of later) list.laterUntil.set(topic, now + taken.laterMs);
  const back = restored.filter(
    ({ topic, wasFollowed }) => wasFollowed || list.topics?.includes(topic)
  );
  const explained = new Set([
    ...(carried.isWhole ? [] : carried.topics),
    ...struck.map(({ change }) => change.topic),
    ...list.changes.filter(({ isSettled }) => !isSettled).map(({ change }) => change.topic),
    ...named.keys(),
    ...refused.map(({ topic }) => topic),
    ...later,
  ]);
  const before = list.topics;
  const gone = (before ?? []).filter((topic) => !topics.includes(topic) && !explained.has(topic));
  const come =
    before === undefined
      ? []
      : topics.filter((topic) => !before.includes(topic) && !explained.has(topic));
  const takenOn = [...come, ...back.map(({ topic }) => topic)];
  const news = newsOf({
    answered: [...struck.map(({ change }) => change.id), ...removed.answered],
    list: {
      topics,
      leavesOut: got.leaves_out,
      at: client.flaw === "saves the list without its number" ? (list.at ?? at) : at,
    },
    ...(made.length === 0 ? {} : { changes: made }),
    refused,
    takenOff: [...removed.takenOff, ...gone.map((topic) => ({ topic, reason: ELSEWHERE }))],
    takenOn: takenOn.map((topic) => ({ topic, reason: ELSEWHERE })),
    ...(taken.pathChangeSaved === undefined ? {} : { pathChangeSaved: taken.pathChangeSaved }),
    ...(notices.length === 0 ? {} : { notices }),
    projectRecord: JSON.stringify(Object.fromEntries(list.losses)),
  });
  list.at = at;
  list.base = at;
  list.listId = got.list_id;
  list.topics = topics;
  saveLater(client, {
    news,
    isHolding: back.length > 0,
    whenSaved: () => {
      list.awaitsLaterSave = back.length > 0;
      forgetAnswered(client, news);
      removalsSaved(client, news.takenOff);
    },
  });
}
