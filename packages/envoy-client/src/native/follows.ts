import type {
  HeartbeatMail,
  SessionList,
  SessionListBase,
  SessionListChange,
} from "@legion/contracts/envoy-native";
import { type NamedList, newRemovals, stillTold, type ToldRemovals } from "./removals";
import {
  isAnswerBeingSaved,
  isRemovalBeingSaved,
  type ListAt,
  listAt,
  listBase,
  type NewsQueue,
  queueNews,
  type TakenOff,
  type TopicChange,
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
  readonly savedNews: number;
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly debts: ListDebts;
  readonly topics: readonly string[];
  readonly changes: readonly PendingChange[];
}

export interface TakenList {
  readonly list: SessionList;
  readonly savedNews: number;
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
  readonly trying: ReadonlySet<string>;
  readonly listAnswers: number;
  readonly savedNews: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly after: number; readonly listSeq: bigint | null };
  readonly list?: SessionList;
  readonly savedList?: SessionMailOptions["savedList"];
  readonly told: ToldRemovals;
  readonly hostTopics?: ReadonlySet<string>;
  readonly pathChangeSaved?: string;
  readonly lostList?: {
    readonly base: SessionListBase | null;
    readonly topics: readonly string[];
    readonly changes: readonly PendingChange[];
  };
  readonly hostQuestion?: { readonly taken?: TakenList; readonly isByMark?: boolean };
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
        : {
            base: listBase(options.savedList.at),
            savedList: options.savedList,
            hostTopics: new Set(options.savedList.topics),
          }),
      told: new Map(),
      trying: new Set(),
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
  return { ...rest, version: state.version + 1, trying: new Set() };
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
  state.hostQuestion !== undefined && !state.news.some(({ holds }) => holds !== undefined);

export const isSignInOwed = (state: Follows): boolean =>
  state.debts.start !== undefined || state.debts.rights !== undefined;

export const isRecoveryOpen = (state: Follows): boolean => state.listAsk !== undefined;

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (
    state.endIsOut ||
    state.open !== undefined ||
    state.hostQuestion !== undefined ||
    state.news.some(({ holds }) => holds === "list")
  )
    return undefined;
  const lost = state.lostList;
  const signIn = isSignInOwed(state);
  let changes: readonly PendingChange[] = lost?.changes ?? [];
  if (lost === undefined && !signIn) {
    changes = [...state.changes.values()].filter(
      (word) =>
        (word.until === undefined || now >= word.until) &&
        !isAnswerBeingSaved(state, word.id) &&
        !(word.kind === "follow" && isRemovalBeingSaved(state, word.topic))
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
    savedNews: state.savedNews,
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
    : {
        state: {
          ...state,
          calls: call.call,
          open: call,
          trying: new Set([...state.trying, ...call.add]),
        },
        call,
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

export const isOfKnownTopic = ({ kind, wasFollowed }: Omit<TopicChange, "topic">): boolean =>
  kind === "follow" && wasFollowed === true;

/** The follows of these topics that end with the notice of their removal, as far as the library has them now. */
export function endedBy(state: Follows, removals: readonly TakenOff[]): readonly string[] {
  return removals
    .flatMap(({ topic }) => {
      const word = state.changes.get(topic);
      return word === undefined ? [] : chain(word).filter(isOfKnownTopic);
    })
    .map(({ id }) => id)
    .filter((id) => !isAnswerBeingSaved(state, id));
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
  const told = stillTold(state.told, word.taken_off, sent.savedNews);
  const takenOff = newRemovals(told, word.taken_off).filter(
    ({ topic }) => !state.trying.has(topic)
  );
  return queueNews(tell(heard(state, word), told, takenOff, word), {
    answered: endedBy(state, takenOff),
    takenOff,
  });
}

/** Keeps what stays told, and these removals as told by the next notice, which the caller queues. */
export function tell(
  state: Follows,
  told: ToldRemovals,
  removals: readonly TakenOff[],
  { log_id, list_seq }: NamedList
): Follows {
  const removal = { notice: state.newsCount + 1, list: { log_id, list_seq } };
  const next = new Map([...told, ...removals.map(({ topic }) => [topic, removal] as const)]);
  return {
    ...state,
    told: next,
    saved: new Set([...state.saved].filter((topic) => told.has(topic) || !state.told.has(topic))),
    ...(state.hostTopics === undefined
      ? {}
      : { hostTopics: new Set([...state.hostTopics].filter((topic) => !next.has(topic))) }),
  };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
