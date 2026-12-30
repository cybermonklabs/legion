import type {
  HeartbeatMail,
  SessionListBase,
  SessionListChange,
} from "@legion/contracts/envoy-native";
import type { ProjectRecord } from "./project-record";
import { type NamedList, newRemovals, stillTold, type ToldRemovals } from "./removals";
import {
  isPartOf,
  joined,
  type PendingChange,
  readyChanges,
  wordsOnceSaved,
} from "./session-changes";
import {
  isOfKnownTopic,
  listAt,
  listBase,
  listOnceSaved,
  type NewsQueue,
  queueNews,
  type SavedList,
  type TakenOff,
  type TopicChange,
} from "./session-news";
import { newProjects, type SessionProjects } from "./session-projects";
import {
  type HeardList,
  type ListRights,
  type ListSending,
  lapse,
  pausedUntil,
} from "./session-rights";

/**
 * What the host has saved and gives back at a start.
 * `listConfirmedAt`: the newest `MailStatus.listConfirmedAt` that it saved, or else the time at which it found its record
 * lost, or else the time at which this session first connected on this path. The host saves that time before it opens the
 * mail. Mail counts as missing from then on where an answer names a loss, with or without a `savedList`.
 * `projectRecord`: the newest one that it saved, `none` if this session never had one, `lost` if the host has it no more.
 */
export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly listConfirmedAt: number;
  readonly projectRecord?: ProjectRecord | "none" | "lost";
  readonly savedList?: Pick<SavedList, "at" | "topics">;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: boolean;
  readonly isNew: boolean;
}

export interface ListDebts {
  readonly start?: number;
  readonly rights?: number;
}

export interface ListCall extends Omit<SessionListChange, "request_id">, ListSending {
  readonly savedNews: number;
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly debts: ListDebts;
  readonly changes: readonly PendingChange[];
}

/** The list of a `changed`. It is taken in at once, or once the host has named its topics. */
export interface TakenList extends HeardList {
  readonly savedNews: number;
}

export interface Follows extends NewsQueue {
  readonly base?: SessionListBase;
  /** The list that an answer of this program named last. It outlives the base, since the end of the session names it. */
  readonly newestList?: string;
  readonly firstList?: SessionListBase;
  readonly debts: ListDebts;
  readonly debtCount: number;
  readonly under: ListRights;
  readonly projects: SessionProjects;
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  /** The sign-in that the newest try carries: with another one a list takes the place of those that are out. */
  readonly signInOut?: number;
  readonly trying: ReadonlySet<string>;
  readonly listAnswers: number;
  readonly savedNews: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly after: number; readonly listSeq: bigint | null };
  readonly told: ToldRemovals;
  readonly pathChangeSaved?: string;
  readonly lostList?: {
    readonly base: SessionListBase | null;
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
      under: { stored: new Map() },
      projects: newProjects(options.projectRecord, options.listConfirmedAt),
      ...(options.savedList === undefined
        ? {}
        : { base: listBase(options.savedList.at), savedList: options.savedList }),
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
  const next = {
    ...rest,
    ...(why === "log" || base === undefined ? {} : { base }),
    ...(why === "start" && firstList !== undefined ? { firstList } : {}),
  };
  return owe(next, why === "rights" ? "rights" : "start");
}

export function owe(state: Follows, debt: keyof ListDebts): Follows {
  const debtCount = state.debtCount + 1;
  return { ...state, debtCount, debts: { ...state.debts, [debt]: debtCount } };
}

export const isHostAsked = (state: Follows): boolean =>
  state.hostQuestion !== undefined && !state.news.some(({ holds }) => holds !== undefined);

const isSignInOwed = (state: Follows): boolean =>
  state.debts.start !== undefined || state.debts.rights !== undefined;

/** Whether the mail waits for a list of ours. It does not for one that is owed only since a list came from other rights. */
export const isMailHeld = (state: Follows): boolean =>
  state.debts.start !== undefined || state.firstList === undefined;

/** Whether a list that goes now states nothing but our rights, on a list that came from others. */
export const isPassive = (state: Follows, now: number): boolean =>
  state.debts.rights !== undefined &&
  !isMailHeld(state) &&
  state.saved.size === 0 &&
  readyChanges(state, now).length === 0;

export const passiveListAt = (state: Follows, now: number): number =>
  isPassive(state, now) ? pausedUntil(state.under) : -Infinity;

export const isRecoveryOpen = (state: Follows): boolean => state.listAsk !== undefined;

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (
    state.endIsOut ||
    state.open !== undefined ||
    state.hostQuestion !== undefined ||
    state.news.some(({ holds }) => holds === "list") ||
    now < passiveListAt(state, now)
  )
    return undefined;
  const lost = state.lostList;
  const signIn = isSignInOwed(state);
  let changes: readonly PendingChange[] = (lost?.changes ?? []).filter(({ topic, id }) =>
    isPartOf(state.changes.get(topic), id)
  );
  if (lost === undefined && !signIn) {
    changes = readyChanges(state, now);
    const splitting = changes.filter((word) => state.split.includes(word.id));
    if (splitting.length > 0) {
      const ends = splitting.filter((word) => word.kind === "unfollow");
      changes = ends.length > 0 ? ends : splitting.slice(0, 1);
    }
    if (changes.length === 0 && state.saved.size === 0 && state.otherList === undefined)
      return undefined;
  }
  const start = state.debts.start !== undefined;
  const followed = changes.filter(({ kind }) => kind === "follow").map(({ topic }) => topic);
  return {
    call: state.calls + 1,
    version: state.version,
    sentAt: now,
    ...(state.under.list === undefined ? {} : { over: state.under.list.context_id }),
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
    new_session: state.isNew,
    ...(start && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add: (lost?.base ?? null) === null ? followed : (listOnceSaved(state)?.topics ?? []),
    remove: changes.filter((word) => word.kind === "unfollow").map((word) => word.topic),
    saved: [...state.saved],
    changes,
  };
}

export function startList(
  before: Follows,
  now: number
): { readonly state: Follows; readonly call: ListCall } | undefined {
  const { start } = before.debts;
  const isReplacing = start !== undefined && start !== before.signInOut;
  const state = isReplacing ? { ...reconnect(before), signInOut: start } : before;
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

/** The follows of these topics that end with the notice of their removal, as far as the library has them now. */
export const endedBy = (state: Follows, removals: readonly TakenOff[]): readonly string[] =>
  removals
    .flatMap(({ topic }) => wordsOnceSaved(state, topic).filter(isOfKnownTopic))
    .map(({ id }) => id);

function heard(state: Follows, word: Extract<HeartbeatMail, { readonly state: "known" }>): Follows {
  if (state.lostList !== undefined) return state;
  const isAsking = state.hostQuestion !== undefined;
  if (!isAsking && state.base !== undefined && state.base.log_id !== word.log_id)
    return signIn(state, "log");
  const next = isAsking ? state : withNumber(state, word);
  return state.debts.start === undefined &&
    (word.replaces_wanted || (word.list_seq === null && state.base === undefined))
    ? signIn(next, "start")
    : next;
}

function withNumber(state: Follows, { list_seq }: Pick<NamedList, "list_seq">): Follows {
  if (state.base === undefined) return state;
  if (list_seq === null && isSignInOwed(state)) return { ...state, under: lapse(state.under) };
  if (list_seq === state.base.list_seq || list_seq === state.otherList?.listSeq) return state;
  const { after = state.calls } = state.otherList ?? {};
  return { ...state, otherList: { after, listSeq: list_seq } };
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
  };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
