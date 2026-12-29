import type {
  HeartbeatMail,
  SessionList,
  SessionListBase,
  SessionListChange,
} from "@legion/contracts/envoy-native";
import {
  isAnswerBeingSaved,
  type ListAt,
  listAt,
  listBase,
  type NewsQueue,
  queueNews,
  type TopicChange,
  unsavedRemovals,
} from "./session-news";

export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly savedList?: { readonly at: ListAt; readonly topics: readonly string[] };
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: boolean;
  readonly isNew: boolean;
}

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly { readonly id: string; readonly kind: TopicChange["kind"] }[];
}

export interface ListCall extends Omit<SessionListChange, "request_id"> {
  readonly call: number;
  readonly version: number;
  readonly context_id?: string;
  readonly signIn: boolean;
  readonly topics: readonly string[];
  readonly changes: readonly PendingChange[];
}

export interface Follows extends NewsQueue {
  readonly base?: SessionListBase & { readonly list_id?: string };
  readonly firstList?: SessionListBase;
  readonly due?: "start" | "whole" | "rights";
  readonly context_id?: string;
  readonly listContext?: string;
  readonly refreshedFor?: number;
  readonly foreignDue?: boolean;
  readonly storedContext?: string;
  readonly rightsLists?: ReadonlyMap<string, number>;
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  readonly listAnswers: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly list_seq: bigint; readonly after: number };
  readonly list?: SessionList;
  readonly savedList?: SessionMailOptions["savedList"];
  readonly pathChangeSaved?: string;
  readonly whole:
    | "none"
    | "wanted"
    | "saving-empty"
    | "ready-empty"
    | "ready-list"
    | { readonly at: ListAt; readonly topics: readonly string[] };
  readonly recovery?: { readonly list: SessionList } | "saving";
  readonly listWasAsked: boolean;
  readonly firstPageHadGap?: boolean;
  readonly split: readonly string[];
  readonly endIsOut: boolean;
}

export function newFollows(options: SessionMailOptions): Follows {
  return change(
    {
      due: "start",
      ...(options.savedList === undefined
        ? {}
        : { base: listBase(options.savedList.at), savedList: options.savedList }),
      ...(options.pathChangeSaved === undefined
        ? {}
        : { pathChangeSaved: options.pathChangeSaved }),
      changes: new Map(),
      saved: new Set(),
      isNew: options.isNew,
      version: 0,
      calls: 0,
      listAnswers: 0,
      answeredCall: 0,
      news: [],
      newsCount: 0,
      whole: "none",
      listWasAsked: options.listWasAsked ?? false,
      split: [],
      endIsOut: false,
    },
    options.changes
  );
}

export function change(state: Follows, words: readonly TopicChange[]): Follows {
  return { ...state, changes: joined(state.changes, words) };
}

export function chain({ before, id, kind }: PendingChange): PendingChange["before"] {
  return [...before, { id, kind }];
}

function joined(
  words: ReadonlyMap<string, PendingChange>,
  newer: readonly TopicChange[]
): Map<string, PendingChange> {
  const changes = new Map(words);
  for (const word of newer) {
    const previous = changes.get(word.topic);
    const older = previous === undefined ? [] : chain(previous);
    if (older.some(({ id }) => id === word.id)) continue;
    changes.delete(word.topic);
    changes.set(word.topic, { ...word, before: older });
  }
  return changes;
}

export function reconnect(state: Follows): Follows {
  const { open, ...rest } = state;
  return { ...rest, version: state.version + 1 };
}

export function retryList(state: Follows): Follows {
  const { open, ...rest } = state;
  return rest;
}

export function signIn(state: Follows, why: "rights" | "log" | "start"): Follows {
  const source = why === "start" ? state : reconnect(state);
  const { base, firstList, ...rest } = source;
  return {
    ...rest,
    ...(why === "log" || base === undefined ? {} : { base }),
    ...(why === "start" && firstList !== undefined ? { firstList } : {}),
    due: why === "log" ? "start" : (state.due ?? (why === "rights" ? "rights" : "start")),
  };
}


export function withWhole(
  state: Follows,
  words: readonly TopicChange[]
): ReadonlyMap<string, PendingChange> {
  const changes = joined(new Map(), words);
  for (const [topic, word] of state.changes) {
    const listed = changes.get(topic);
    if (listed === undefined || listed.id === word.id) changes.set(topic, word);
    else if (isAnswerBeingSaved(state, word.id))
      changes.set(topic, { ...listed, before: [...chain(word), ...listed.before] });
    else changes.set(topic, { ...word, before: [...chain(listed), ...word.before] });
  }
  return changes;
}

export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const ended = new Set(entry.news.answered);
  const changes = new Map<string, PendingChange>();
  for (const [topic, word] of state.changes) {
    if (!ended.has(word.id))
      changes.set(topic, { ...word, before: word.before.filter((older) => !ended.has(older.id)) });
  }
  const saved = new Set(state.saved);
  for (const word of entry.news.takenOff)
    if (word.reason !== "changed_elsewhere") saved.add(word.topic);
  for (const word of entry.news.takenOn) if (word.reason === "move") saved.add(word.topic);
  return {
    ...state,
    changes,
    saved,
    ...(entry.news.list === undefined
      ? {}
      : { savedList: { at: entry.news.list.at, topics: entry.news.list.topics } }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news: state.news.slice(1),
    ...(entry.news.followsGone ? { whole: "ready-empty" as const } : {}),
    ...(entry.news.listWasAsked ? { listWasAsked: true } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  };
}

function heard(state: Follows, word: Extract<HeartbeatMail, { readonly state: "known" }>): Follows {
  if (state.due === "whole") return state;
  if (state.base !== undefined && state.base.log_id !== word.log_id) return signIn(state, "log");
  if ((word.list_seq === null || word.replaces_wanted) && state.due === undefined)
    return signIn(state, "start");
  if (
    state.base === undefined ||
    word.list_seq === null ||
    word.list_seq === state.base.list_seq ||
    state.otherList !== undefined
  )
    return state;
  return { ...state, otherList: { list_seq: word.list_seq, after: state.calls } };
}
export function heartbeat(
  state: Follows,
  listAnswers: number,
  word: Extract<HeartbeatMail, { readonly state: "known" }>
): Follows {
  if (state.endIsOut || listAnswers !== state.listAnswers) return state;
  const next = heard(state, word);
  return queueNews(next, { takenOff: unsavedRemovals(next, word.taken_off) });
}

export function gapSaved(state: Follows): Follows {
  return { ...state, listWasAsked: false };
}

export function firstPage(
  state: Follows,
  hasGap: boolean
): { readonly state: Follows; readonly followsSlept: boolean } {
  if (!state.listWasAsked || state.firstPageHadGap !== undefined)
    return { state, followsSlept: false };
  const judged = { ...state, firstPageHadGap: hasGap };
  return hasGap
    ? { state: judged, followsSlept: true }
    : {
        state: queueNews(judged, { listAskIsOver: true }),
        followsSlept: false,
      };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
