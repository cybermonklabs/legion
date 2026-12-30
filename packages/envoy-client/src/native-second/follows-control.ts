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
  readonly before: readonly Omit<TopicChange, "topic">[];
}

export interface ListCall extends Omit<SessionListChange, "request_id"> {
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly topics: readonly string[];
  readonly changes: readonly PendingChange[];
}

export interface Follows extends NewsQueue {
  readonly base?: SessionListBase & { readonly list_id?: string };
  readonly firstList?: SessionListBase;
  readonly due?: "start" | "whole" | "rights";
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  readonly listAnswers: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly after: number };
  readonly list?: SessionList;
  readonly savedList?: SessionMailOptions["savedList"];
  readonly pathChangeSaved?: string;
  readonly whole:
    | "none"
    | "saving-mark"
    | "wanted"
    | "saving-empty"
    | "ready-empty"
    | "ready-list"
    | { readonly at: ListAt; readonly topics: readonly string[] };
  readonly recovery?: { readonly list: SessionList; readonly due?: "start" | "rights" } | "saving";
  readonly listWasAsked: boolean;
  readonly isPastGaps?: true;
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

export function chain({ before, topic, until, ...word }: PendingChange): PendingChange["before"] {
  return [...before, word];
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

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (state.endIsOut || state.open !== undefined) return undefined;
  if (state.recovery === "saving") return undefined;
  const restoring = typeof state.whole === "object" ? state.whole : undefined;
  const isMarkBeingSaved = state.news.some(({ news }) => news.listWasAsked);
  if (
    state.due === "whole" &&
    (restoring === undefined
      ? state.whole !== "ready-empty" && state.whole !== "ready-list"
      : isMarkBeingSaved)
  )
    return undefined;
  let changes: readonly PendingChange[] = [];
  if (state.due === "whole") {
    changes =
      state.whole === "ready-empty" || restoring !== undefined
        ? []
        : [...state.changes.values()].filter((word) => word.kind === "follow");
  } else if (state.due === undefined) {
    changes = [...state.changes.values()].filter(
      (word) =>
        (word.until === undefined || now >= word.until) && !isAnswerBeingSaved(state, word.id)
    );
    const splitting = changes.filter((word) => state.split.includes(word.id));
    if (splitting.length > 0) {
      const ends = splitting.filter((word) => word.kind === "unfollow");
      changes = ends.length > 0 ? ends : splitting.slice(0, 1);
    }
    if (changes.length === 0 && state.saved.size === 0 && state.otherList === undefined)
      return undefined;
  }
  return {
    call: state.calls + 1,
    version: state.version,
    signIn: state.due !== undefined,
    start: state.due === "start" || state.due === "whole",
    whole: state.due === "whole",
    base:
      restoring !== undefined
        ? listBase(restoring.at)
        : state.due === "whole" || state.base === undefined
          ? null
          : listBase(listAt(state.base)),
    topics: restoring?.topics ?? state.list?.topics ?? state.savedList?.topics ?? [],
    new_session: state.isNew,
    ...((state.due === "start" || state.due === "whole") && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add:
      restoring?.topics ??
      changes.filter((word) => word.kind === "follow").map((word) => word.topic),
    remove: changes.filter((word) => word.kind === "unfollow").map((word) => word.topic),
    saved: [...state.saved],
    changes,
  };
}

export function startList(
  state: Follows,
  now: number
): { readonly state: Follows; readonly call: ListCall } | undefined {
  const call = nextList(state, now);
  return call === undefined
    ? undefined
    : { state: { ...state, calls: call.call, open: call }, call };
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

function withoutMarks({ wasFollowed, before, ...word }: PendingChange): PendingChange {
  return { ...word, before: before.map(({ id, kind }) => ({ id, kind })) };
}

export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const ended = new Set(entry.news.answered);
  const changes = new Map<string, PendingChange>();
  const told = new Set(entry.news.takenOn.map(({ topic }) => topic));
  for (const [topic, word] of state.changes) {
    if (ended.has(word.id)) continue;
    const waiting = { ...word, before: word.before.filter((older) => !ended.has(older.id)) };
    changes.set(topic, told.has(topic) ? withoutMarks(waiting) : waiting);
  }
  const saved = new Set(state.saved);
  for (const word of entry.news.takenOff)
    if (word.reason !== "changed_elsewhere") saved.add(word.topic);
  for (const word of entry.news.takenOn) if (word.reason === "move") saved.add(word.topic);
  const { recovery, ...rest } = state;
  const news = state.news.slice(1);
  const isOver = recovery === "saving" && news.every((later) => later.news.list === undefined);
  return {
    ...rest,
    ...(recovery === undefined || isOver ? {} : { recovery }),
    changes,
    saved,
    ...(entry.news.list === undefined
      ? {}
      : { savedList: { at: entry.news.list.at, topics: entry.news.list.topics } }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news,
    ...(entry.news.followsGone ? { whole: "ready-empty" as const } : {}),
    ...(entry.news.listWasAsked ? marked(state) : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  };
}

function heard(state: Follows, word: Extract<HeartbeatMail, { readonly state: "known" }>): Follows {
  if (state.due === "whole") return state;
  if (state.base !== undefined && state.base.log_id !== word.log_id) return signIn(state, "log");
  const isNone = word.list_seq === null;
  if (state.due === undefined && (word.replaces_wanted || (isNone && state.base === undefined)))
    return signIn(state, "start");
  if (
    state.base === undefined ||
    (isNone && state.due !== undefined) ||
    word.list_seq === state.base.list_seq ||
    state.otherList !== undefined
  )
    return state;
  return { ...state, otherList: { after: state.calls } };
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

const marked = ({ whole }: Follows): Pick<Follows, "listWasAsked" | "whole"> => ({
  listWasAsked: true,
  whole: whole === "saving-mark" ? "wanted" : whole,
});

export const isAskMarked = (state: Follows): boolean =>
  state.listWasAsked && !state.news.some(({ news }) => news.listAskIsOver);

export function pastGaps(state: Follows): Follows {
  return isAskMarked(state) ? { ...state, isPastGaps: true } : state;
}

export function endAsk(state: Follows): Follows {
  if (!state.isPastGaps) return state;
  const { isPastGaps, ...rest } = state;
  return queueNews(rest, { listAskIsOver: true });
}

export function askEndFailed(state: Follows, id: number): Follows {
  const [first, ...later] = state.news;
  const isOvertaken = later.some(({ news }) => news.listWasAsked);
  if (first?.id !== id || !first.news.listAskIsOver || !isOvertaken) return state;
  return { ...state, ...marked(state), news: later.filter(({ news }) => !news.listWasAsked) };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
