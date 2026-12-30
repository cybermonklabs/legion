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

export interface ListDebts {
  readonly start?: number;
  readonly rights?: number;
}

export interface ListCall extends Omit<SessionListChange, "request_id"> {
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly debts: ListDebts;
  readonly topics: readonly string[];
  readonly changes: readonly PendingChange[];
}

export interface Follows extends NewsQueue {
  readonly base?: SessionListBase & { readonly list_id?: string };
  readonly firstList?: SessionListBase;
  readonly debts: ListDebts;
  readonly debtCount: number;
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  readonly listAnswers: number;
  readonly savedNews: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly after: number; readonly listSeq: bigint | null };
  readonly list?: SessionList;
  readonly savedList?: SessionMailOptions["savedList"];
  readonly pathChangeSaved?: string;
  readonly lostList?: {
    readonly base: SessionListBase | null;
    readonly topics: readonly string[];
    readonly changes: readonly PendingChange[];
  };
  readonly hostQuestion?: { readonly list?: SessionList };
  readonly listWasAsked: boolean;
  readonly listAsk?: number;
  readonly askCount: number;
  readonly isPastGaps?: true;
  readonly split: readonly string[];
  readonly endIsOut: boolean;
}

/** What had been answered and saved when a call went out: its answer is older than all that came since. */
export type ListMoment = Pick<Follows, "listAnswers" | "savedNews">;

export function newFollows(options: SessionMailOptions): Follows {
  return change(
    {
      debts: { start: 1 },
      debtCount: 1,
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
      savedNews: 0,
      answeredCall: 0,
      news: [],
      newsCount: 0,
      listWasAsked: options.listWasAsked ?? false,
      ...(options.listWasAsked ? { listAsk: 1 } : {}),
      askCount: options.listWasAsked ? 1 : 0,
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
    debtCount: state.debtCount + 1,
    debts: { ...state.debts, [why === "rights" ? "rights" : "start"]: state.debtCount + 1 },
  };
}

export const isHostAsked = (state: Follows): boolean =>
  state.hostQuestion !== undefined && !state.news.some(({ holdsList }) => holdsList);

export const isSignInOwed = (state: Follows): boolean =>
  state.debts.start !== undefined || state.debts.rights !== undefined;

export const isRecoveryOpen = (state: Follows): boolean => state.listAsk !== undefined;

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (
    state.endIsOut ||
    state.open !== undefined ||
    state.hostQuestion !== undefined ||
    state.news.some(({ holdsList }) => holdsList)
  )
    return undefined;
  const lost = state.lostList;
  const signIn = isSignInOwed(state);
  let changes: readonly PendingChange[] = lost?.changes ?? [];
  if (lost === undefined && !signIn) {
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
  const start = state.debts.start !== undefined;
  return {
    call: state.calls + 1,
    version: state.version,
    signIn,
    debts: state.debts,
    start,
    whole: lost !== undefined,
    base:
      lost !== undefined
        ? lost.base
        : state.base === undefined
          ? null
          : listBase(listAt(state.base)),
    topics: lost?.topics ?? state.list?.topics ?? state.savedList?.topics ?? [],
    new_session: state.isNew,
    ...(start && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add: lost?.topics ?? changes.filter((word) => word.kind === "follow").map((word) => word.topic),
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
  const { listAsk, ...rest } = state;
  return {
    ...rest,
    changes,
    saved,
    ...(entry.news.list === undefined
      ? {}
      : { savedList: { at: entry.news.list.at, topics: entry.news.list.topics } }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news: state.news.slice(1),
    savedNews: id,
    ...(listAsk === undefined || entry.endsAsk === listAsk ? {} : { listAsk }),
    ...(entry.news.listWasAsked ? { listWasAsked: true } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  };
}

function heard(state: Follows, word: Extract<HeartbeatMail, { readonly state: "known" }>): Follows {
  if (state.lostList !== undefined) return state;
  const isAsking = state.hostQuestion !== undefined;
  if (!isAsking && state.base !== undefined && state.base.log_id !== word.log_id)
    return signIn(state, "log");
  const isNone = word.list_seq === null;
  if (
    state.debts.start === undefined &&
    (word.replaces_wanted || (isNone && state.base === undefined))
  )
    return signIn(state, "start");
  if (
    isAsking ||
    state.base === undefined ||
    (isNone && isSignInOwed(state)) ||
    word.list_seq === state.base.list_seq ||
    word.list_seq === state.otherList?.listSeq
  )
    return state;
  return { ...state, otherList: { after: state.calls, listSeq: word.list_seq } };
}

export function heartbeat(
  state: Follows,
  sent: ListMoment,
  word: Extract<HeartbeatMail, { readonly state: "known" }>
): Follows {
  if (state.endIsOut || sent.listAnswers !== state.listAnswers) return state;
  const next = heard(state, word);
  return queueNews(next, { takenOff: unsavedRemovals(next, word.taken_off) });
}

export function pastGaps(state: Follows): Follows {
  return isRecoveryOpen(state) && !state.news.some(({ news }) => news.listAskIsOver)
    ? { ...state, isPastGaps: true }
    : state;
}

export function endAsk(state: Follows): Follows {
  if (!state.isPastGaps) return state;
  const { isPastGaps, ...rest } = state;
  return queueNews(
    rest,
    { listAskIsOver: true },
    state.listAsk === undefined ? {} : { endsAsk: state.listAsk }
  );
}

export function askEndFailed(state: Follows, id: number): Follows {
  const [first, ...later] = state.news;
  const isOvertaken = later.some(({ news }) => news.listWasAsked);
  if (first?.id !== id || !first.news.listAskIsOver || !isOvertaken) return state;
  const news = later.filter(({ news }) => !news.listWasAsked);
  return { ...state, listWasAsked: true, news };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
