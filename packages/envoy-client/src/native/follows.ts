import type {
  HeartbeatMail,
  SessionListBase,
  SessionListChange,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ProjectRecord } from "./project-record";
import {
  type NamedList,
  type NewsMoment,
  newRemovals,
  stillTold,
  type ToldRemovals,
} from "./removals";
import {
  followsOfKnownTopics,
  isHeldByRemoval,
  isPartOf,
  joined,
  type NamedChanges,
  type PendingChange,
  readyChanges,
  wordsOnceSaved,
} from "./session-changes";
import {
  isOfKnownTopic,
  isRemovalBeingSaved,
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
  askSignIn,
  type HeardList,
  type ListRights,
  type ListSending,
  lapse,
  needsSignIn,
  pausedUntil,
  type SessionUnder,
  signedIn,
} from "./session-rights";

/**
 * What the host has saved and gives back at a start.
 * `listConfirmedAt`: the newest `MailStatus.listConfirmedAt` that it saved, or else the time at which it found its record
 * lost, or else the time at which this session first connected on this path. The host saves that time before it opens the
 * mail. Mail counts as missing from then on where an answer names a loss, with or without a `savedList`.
 * `projectRecord`: the newest one that it saved, `none` if this session never had one, `lost` if the host has it no more.
 * `handledBefore`: what the end of the session before gave, in the same program. While it is a promise the session opens
 * and claims its roles, and only its first list waits. Where that promise fails, the list goes without ids.
 */
export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly listConfirmedAt: number;
  readonly projectRecord?: ProjectRecord | "none" | "lost";
  readonly savedList?: Pick<SavedList, "at" | "topics">;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: boolean;
  readonly handledBefore?: readonly string[] | Promise<readonly string[]>;
  readonly isNew: boolean;
}

export interface ListDebts {
  readonly start?: number;
  readonly rights?: number;
}

export interface ListCall extends Omit<SessionListChange, "request_id">, ListSending, NewsMoment {
  readonly call: number;
  readonly version: number;
  readonly debts: ListDebts;
  readonly changes: readonly PendingChange[];
  readonly notices: SavedNotices;
}

/** The most that the names of one list, or of one part of a call, can have as JSON. */
const LIST_BYTES = 64_000;

/** By topic: the notice of its removal, which the host has saved and the service has not heard so. */
export type SavedNotices = ReadonlyMap<string, number>;

/** The list of a `changed`. It is taken in at once, or once the host has named its topics. */
export interface TakenList extends HeardList, NewsMoment {}

/**
 * The whole list that is owed since `no_list`. It carries both words of that answer, and a host that saved them would send
 * them after a loss that they say nothing about.
 */
export interface LostList {
  readonly base: SessionListBase | null;
  readonly lastWrite: string | null;
  readonly cameBy?: bigint;
  /** What the host has named for it. Without this it is the list that the host has saved. */
  readonly given?: readonly PendingChange[];
  readonly isGone?: true;
}

export interface Follows extends NewsQueue, NamedChanges {
  readonly session: string;
  readonly base?: SessionListBase;
  /** The list that the answer to the newest call named. It outlives the base, since the end of the session names it. */
  readonly newestList?: { readonly id: string; readonly call: number };
  readonly firstList?: SessionListBase;
  readonly debts: ListDebts;
  readonly debtCount: number;
  readonly under: ListRights;
  readonly projects: SessionProjects;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  /** The sign-in that the newest try carries: with another one a list takes the place of those that are out. */
  readonly signInOut?: number;
  /** The sign-in that is owed since a read heard `no_list`, and the one that was owed before: what pays that one pays both. */
  readonly refusedRead?: { readonly debt: number; readonly before: number };
  readonly trying: ReadonlySet<string>;
  readonly saved: SavedNotices;
  /** By topic: the refusal that the host was told last. It is news again once the host has changed the topic or a list has had it. */
  readonly refusals: ReadonlyMap<string, SessionTopicRefusal>;
  readonly savedNews: number;
  readonly answeredCall: number;
  readonly otherList?: {
    readonly after: number;
    readonly listSeq: bigint | null;
    readonly write: string | null;
  };
  readonly told: ToldRemovals;
  readonly pathChangeSaved?: string;
  readonly lostList?: LostList;
  readonly hostQuestion?: { readonly taken?: TakenList; readonly isByMark?: boolean };
  readonly listWasAsked: boolean;
  readonly listAsk?: number;
  readonly askCount: number;
  readonly isPastGaps?: true;
  /** The parts of the calls that were too long. One that `isApart` was so together with notices, and goes after them. */
  readonly split: readonly { readonly ids: readonly string[]; readonly isApart: boolean }[];
  /** How many notices one list names: more of them were too long for one call. */
  readonly mostNotices: number;
  readonly endIsOut: boolean;
  readonly wordsOut: ReadonlyMap<string, number>;
}

/** What had been answered and saved when a call went out: its answer is older than all that came since. */
export type ListMoment = Pick<Follows, "answeredCall" | "savedNews">;

export function newFollows(session: string, options: SessionMailOptions): Follows {
  return change(
    {
      session,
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
      named: new Map(),
      leftOut: new Map(),
      saved: new Map(),
      refusals: new Map(),
      isNew: options.isNew,
      version: 0,
      calls: 0,
      savedNews: 0,
      answeredCall: 0,
      news: [],
      newsCount: 0,
      listWasAsked: options.listWasAsked ?? false,
      ...(options.listWasAsked ? { listAsk: 1 } : {}),
      askCount: 1,
      split: [],
      mostNotices: Infinity,
      endIsOut: false,
      wordsOut: new Map(options.changes.map(({ id }) => [id, 1])),
    },
    options.changes
  );
}

export function withoutTopics<V>(
  from: ReadonlyMap<string, V>,
  topics: readonly string[]
): ReadonlyMap<string, V> {
  return new Map([...from].filter(([topic]) => !topics.includes(topic)));
}

const isTooLong = ({ topic }: TopicChange): boolean =>
  new TextEncoder().encode(JSON.stringify([topic])).length > LIST_BYTES;

export function change(state: Follows, words: readonly TopicChange[]): Follows {
  const topics = words.map(({ topic }) => topic);
  const next = {
    ...state,
    refusals: withoutTopics(state.refusals, topics),
    changes: joined(
      state.changes,
      words.filter((word) => !isTooLong(word)),
      state.leftOut
    ),
    leftOut: withoutTopics(state.leftOut, topics),
  };
  const none = words.filter(isTooLong);
  const follows = none.filter(({ kind }) => kind === "follow");
  return queueNews(
    next,
    {
      answered: none.map(({ id }) => id),
      refused: follows.map(({ topic }) => ({ topic, reason: "list_too_large" })),
    },
    { holds: "host" }
  );
}

export function reconnect(state: Follows): Follows {
  const { open, ...rest } = state;
  return { ...rest, version: state.version + 1, trying: new Set() };
}

export const standUnder = (state: Follows, own: SessionUnder): Follows => ({
  ...state,
  under: { ...state.under, own },
});

/**
 * Where a list can't go before a new token stands: the state once that token has been asked for, which is `state` itself
 * where it had been before.
 */
export function signInFirst(state: Follows, now: number): Follows | undefined {
  if (!needsSignIn(state.under, isPassive(state, now))) return undefined;
  return state.under.signingIn === undefined
    ? { ...state, under: askSignIn(state.under, now) }
    : state;
}

export const signedInAgain = (state: Follows): Follows => ({
  ...state,
  under: signedIn(state.under),
});

/** The service has shown the list that the host has saved: a loss that is heard of later began no sooner than `at`. */
export const confirmedAt = (state: Follows, at: number): Follows => ({
  ...state,
  projects: { ...state.projects, since: at },
});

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
    ...(why === "rights" || firstList === undefined ? {} : { firstList }),
  };
  return owe(next, why === "rights" ? "rights" : "start");
}

/** After a read's `no_list`. */
export function signInForRead(state: Follows): Follows {
  const { start: before } = state.debts;
  const next = signIn(state, "start");
  return before === undefined ? next : { ...next, refusedRead: { debt: next.debtCount, before } };
}

/** Whether no sign-in is owed any more once this list is stored. */
export function paysSignIn({ debts, refusedRead }: Follows, call: ListCall): boolean {
  if (debts.start === undefined || debts.start === call.debts.start) return true;
  return debts.start === refusedRead?.debt && call.debts.start === refusedRead.before;
}

export function owe(state: Follows, debt: keyof ListDebts): Follows {
  const debtCount = state.debtCount + 1;
  return { ...state, debtCount, debts: { ...state.debts, [debt]: debtCount } };
}

export const isHostAsked = (state: Follows): boolean =>
  state.hostQuestion !== undefined && !state.news.some(({ holds }) => holds !== undefined);

/** The notices that the next list can name. It leaves out a topic of which a newer one waits for its `save`. */
const readyNotices = (state: Follows): SavedNotices =>
  new Map(
    [...state.saved]
      .filter(([topic]) => !isRemovalBeingSaved(state, topic))
      .slice(0, state.mostNotices)
  );

const isSignInOwed = (state: Follows): boolean =>
  state.debts.start !== undefined || state.debts.rights !== undefined;

/** Whether the reads wait for a list of ours. They do not for one that is owed only since a list came from other rights. */
export const isMailHeld = (state: Follows): boolean =>
  state.debts.start !== undefined || state.firstList === undefined;

/** Whether a list that goes now states nothing but our rights, on a list that came from others. */
export const isPassive = (state: Follows, now: number): boolean =>
  state.debts.rights !== undefined &&
  !isMailHeld(state) &&
  readyNotices(state).size === 0 &&
  readyChanges(state, now).length === 0;

export const passiveListAt = (state: Follows, now: number): number =>
  isPassive(state, now) ? pausedUntil(state.under) : -Infinity;

export const isRecoveryOpen = (state: Follows): boolean => state.listAsk !== undefined;

export const isListWanted = (state: Follows): boolean =>
  nextList(retryList(state), Infinity) !== undefined;

/** No list can go before the host has given its whole list, or has written what comes before that. */
export const isListWithHost = (state: Follows): boolean =>
  state.hostQuestion !== undefined || state.news.some(({ holds }) => holds === "list");

/** What a list has to say waits for a save or for the host's whole list. */
export const isListHeldBack = (state: Follows): boolean =>
  isListWithHost(state) ||
  [...state.changes.values()].some((word) => isHeldByRemoval(state, word)) ||
  [...state.saved.keys()].some((topic) => isRemovalBeingSaved(state, topic));

const changesOfWhole = (
  state: Follows,
  { given }: LostList,
  kept: readonly string[]
): readonly PendingChange[] =>
  given === undefined
    ? followsOfKnownTopics(state).filter(({ topic }) => !kept.includes(topic))
    : given.filter(({ topic, id }) => isPartOf(state.changes.get(topic), id));

function nextList(state: Follows, now: number): ListCall | undefined {
  if (
    state.endIsOut ||
    state.open !== undefined ||
    isListWithHost(state) ||
    now < passiveListAt(state, now)
  )
    return undefined;
  const lost = state.lostList;
  const notices = readyNotices(state);
  const isRemembered = lost !== undefined && lost.given === undefined;
  const kept = isRemembered ? (listOnceSaved(state)?.topics ?? []) : [];
  let changes = lost === undefined ? [] : changesOfWhole(state, lost, kept);
  if (!isSignInOwed(state)) {
    changes = readyChanges(state, now);
    const ready = new Set(changes.map(({ id }) => id));
    const part = state.split.find(({ ids }) => ids.some((id) => ready.has(id)));
    if (part !== undefined)
      changes =
        part.isApart && notices.size > 0 ? [] : changes.filter(({ id }) => part.ids.includes(id));
    if (changes.length === 0 && notices.size === 0 && state.otherList === undefined)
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
    debts: state.debts,
    start,
    whole: lost !== undefined,
    ...(lost === undefined ? {} : { last_write: lost.lastWrite, came_by: lost.cameBy ?? null }),
    base: lost === undefined ? (state.base ?? null) : lost.base,
    new_session: state.isNew,
    ...(start && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add: [...kept, ...followed],
    remove: changes.filter((word) => word.kind === "unfollow").map((word) => word.topic),
    saved: [...notices.keys()],
    notices,
    changes,
  };
}

/** The newest notice that a list names, where it goes for nothing else. */
export const noticeAlone = (state: Follows, { changes, notices }: ListCall): number | undefined =>
  isSignInOwed(state) || state.otherList !== undefined || changes.length > 0
    ? undefined
    : Math.max(...notices.values());

export function countTries(
  tries: Follows["wordsOut"],
  { changes }: Pick<ListCall, "changes">,
  by: 1 | -1
): Follows["wordsOut"] {
  const next = new Map(tries);
  for (const { id } of changes) next.set(id, (next.get(id) ?? 0) + by);
  return new Map([...next].filter(([, count]) => count > 0));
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
          wordsOut: countTries(state.wordsOut, call, 1),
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
  const named = isAsking ? state : underLog(state, word.log_id);
  if (named !== state) return named;
  const next = isAsking ? state : withNumber(state, word);
  return state.debts.start === undefined && word.replaces_wanted ? signIn(next, "start") : next;
}

/** Another log than that of the library's list asks for a sign-in, once: from then on there is no list to compare. */
export function underLog(state: Follows, log: string): Follows {
  const isOther =
    state.lostList === undefined &&
    state.answeredCall > 0 &&
    state.base !== undefined &&
    state.base.log_id !== log;
  return isOther ? signIn(state, "log") : state;
}

function withNumber(
  state: Follows,
  { log_id, list_seq, list_write: write }: Extract<HeartbeatMail, { readonly state: "known" }>
): Follows {
  if (state.base === undefined) return state;
  const next =
    list_seq === null && isSignInOwed(state) ? { ...state, under: lapse(state.under) } : state;
  if (
    state.base.log_id !== log_id ||
    (list_seq === state.base.list_seq && write === state.base.write) ||
    (list_seq === state.otherList?.listSeq && write === state.otherList.write)
  )
    return next;
  const { after = state.calls } = state.otherList ?? {};
  return { ...next, otherList: { after, listSeq: list_seq, write } };
}

export function heartbeat(
  state: Follows,
  sent: ListMoment,
  word: Extract<HeartbeatMail, { readonly state: "known" }>,
  isEnding = false
): Follows {
  if (state.endIsOut || sent.answeredCall !== state.answeredCall) return state;
  const told = stillTold(state, word, sent);
  const takenOff = newRemovals(told, word.taken_off).filter(
    ({ topic }) => !state.trying.has(topic)
  );
  return queueNews(tell(isEnding ? state : heard(state, word), told, takenOff, word, sent), {
    answered: endedBy(state, takenOff),
    takenOff,
  });
}

/** Keeps what stays told, and these removals as told by the next notice, which the caller queues. */
export function tell(
  state: Follows,
  told: ToldRemovals,
  removals: readonly TakenOff[],
  { log_id, list_seq }: NamedList,
  { savedNews, add = [] }: Pick<ListMoment, "savedNews"> & { readonly add?: readonly string[] }
): Follows {
  const removal = {
    notice: state.newsCount + 1,
    list: { log_id, list_seq },
    calls: state.calls,
  };
  const next = new Map([...told, ...removals.map(({ topic }) => [topic, removal] as const)]);
  const isOwed = (topic: string, notice: number): boolean =>
    told.has(topic) ||
    state.told.get(topic)?.notice !== notice ||
    (savedNews < notice && !add.includes(topic));
  return {
    ...state,
    told: next,
    saved: new Map([...state.saved].filter(([topic, notice]) => isOwed(topic, notice))),
  };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
