import type {
  HeartbeatMail,
  SessionListBase,
  SessionListChange,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ProjectRecord } from "../project-record";
import { signedForWords, standUnderRights } from "./lost-projects";
import {
  type NamedList,
  type NewsMoment,
  newRemovals,
  stillTold,
  type ToldRemovals,
} from "./removals";
import {
  namesDue,
  namesForStart,
  newNames,
  type ReplacedNames,
  type ReplacedSession,
} from "./replaced-names";
import {
  followsOfKnownTopics,
  isHeldByRemoval,
  isPartOf,
  joined,
  type NamedChanges,
  type PendingChange,
  readyChanges,
  upToFollow,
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

export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly listConfirmedAt: number;
  readonly projectRecord?: ProjectRecord | "none" | "lost";
  readonly savedList?: Pick<SavedList, "at" | "topics">;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: boolean;
  readonly handledBefore?: readonly string[] | Promise<readonly string[]>;
  /** The sessions that this one replaced, the newest first, each as the newest `replaced` of a `save` named it, or by its name alone. */
  readonly replaced?: readonly ReplacedSession[];
  readonly isNew: boolean;
}

export interface ListDebts {
  readonly start?: number | undefined;
  readonly rights?: number;
  /** @internal A list under a token from after the save of a word that took a project away. */
  readonly fresh?: number;
}

export interface ListCall extends Omit<SessionListChange, "request_id">, ListSending, NewsMoment {
  readonly call: number;
  readonly version: number;
  readonly debts: ListDebts;
  readonly changes: readonly PendingChange[];
  readonly notices: SavedNotices;
}

const LIST_BYTES = 64_000;

export type SavedNotices = ReadonlyMap<string, number>;

export interface TakenList extends HeardList, NewsMoment {}

export interface LostList {
  readonly base: SessionListBase | null;
  readonly lastWrite: string | null;
  readonly cameBy?: bigint;
  readonly given?: readonly PendingChange[];
  readonly isGone?: true;
}

export interface Follows extends NewsQueue, NamedChanges {
  readonly session: string;
  readonly base?: SessionListBase;
  readonly newestList?: { readonly id: string; readonly call: number };
  readonly firstList?: SessionListBase;
  readonly debts: ListDebts;
  readonly debtCount: number;
  readonly under: ListRights;
  readonly projects: SessionProjects;
  readonly isNew: boolean;
  readonly names: ReplacedNames;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  /** @internal The other logs that have begun a sign-in, until a list stands under them. */
  readonly askedLogs: ReadonlySet<string>;
  readonly signInOut?: number;
  readonly refusedRead?: { readonly debt: number; readonly before: number };
  readonly trying: ReadonlySet<string>;
  readonly saved: SavedNotices;
  readonly refusals: ReadonlyMap<string, SessionTopicRefusal>;
  readonly savedNews: number;
  readonly answeredCall: number;
  /** @internal The calls up to the last answer that can have changed the list. `list_too_large` changes none. */
  readonly changedCall: number;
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
  readonly owesKnewList?: true;
  readonly listAsk?: number;
  readonly askCount: number;
  readonly isPastGaps?: true;
  readonly split: readonly { readonly ids: readonly string[]; readonly isApart: boolean }[];
  readonly mostNotices: number;
  readonly endIsOut: boolean;
  readonly wordsOut: ReadonlyMap<string, number>;
}

export type ListMoment = Pick<Follows, "answeredCall" | "changedCall" | "savedNews">;

export function newFollows(session: string, options: SessionMailOptions): Follows {
  const projects = newProjects(options.projectRecord, options.listConfirmedAt);
  return change(
    {
      session,
      debts: { start: 1, ...(projects.signed.size === 0 ? {} : { fresh: 1 }) },
      debtCount: 1,
      under: { stored: new Map() },
      projects,
      ...(options.savedList === undefined
        ? {}
        : { base: listBase(options.savedList.at), savedList: options.savedList }),
      told: new Map(),
      trying: new Set(),
      askedLogs: new Set(),
      ...(options.pathChangeSaved === undefined
        ? {}
        : { pathChangeSaved: options.pathChangeSaved }),
      changes: new Map(),
      named: new Map(),
      leftOut: new Map(),
      saved: new Map(),
      refusals: new Map(),
      isNew: options.isNew,
      names: newNames(options.replaced),
      version: 0,
      calls: 0,
      savedNews: 0,
      answeredCall: 0,
      changedCall: 0,
      news: [],
      newsCount: 0,
      listWasAsked: options.listWasAsked ?? false,
      ...(options.listWasAsked ? { listAsk: 1 } : {}),
      ...(options.savedList === undefined && !options.listWasAsked ? { owesKnewList: true } : {}),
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
  projects: standUnderRights(
    state.projects,
    own.rights,
    state.under.own?.context_id !== own.context_id
  ),
});

export function signInFirst(state: Follows, now: number): Follows | undefined {
  if (!needsSignIn(state.under, isPassive(state, now))) return undefined;
  return state.under.signingIn === undefined && state.projects.asked === undefined
    ? { ...state, under: askSignIn(state.under, now) }
    : state;
}

export function signedInAgain(state: Follows): Follows {
  const next = { ...state, under: signedIn(state.under) };
  return state.projects.asked === undefined
    ? next
    : owe({ ...next, projects: signedForWords(state.projects) }, "fresh");
}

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

export function signInForRead(state: Follows): Follows {
  const { start: before } = state.debts;
  const next = signIn(state, "start");
  return before === undefined ? next : { ...next, refusedRead: { debt: next.debtCount, before } };
}

export function paysSignIn({ debts, refusedRead }: Follows, call: ListCall): boolean {
  if (debts.start === undefined || debts.start === call.debts.start) return true;
  return debts.start === refusedRead?.debt && call.debts.start === refusedRead.before;
}

export const paysFresh = ({ debts }: Follows, call: ListCall): boolean =>
  debts.fresh !== undefined && call.debts.fresh === debts.fresh;

export function owe(state: Follows, debt: keyof ListDebts): Follows {
  const debtCount = state.debtCount + 1;
  return { ...state, debtCount, debts: { ...state.debts, [debt]: debtCount } };
}

export const isHostAsked = (state: Follows): boolean =>
  state.hostQuestion !== undefined && !state.news.some(({ holds }) => holds !== undefined);

const readyNotices = (state: Follows): SavedNotices =>
  new Map(
    [...state.saved]
      .filter(([topic]) => !isRemovalBeingSaved(state, topic))
      .slice(0, state.mostNotices)
  );

const isSignInOwed = ({ debts }: Follows): boolean =>
  debts.start !== undefined || debts.rights !== undefined || debts.fresh !== undefined;

export const isMailHeld = (state: Follows): boolean =>
  state.debts.start !== undefined || state.firstList === undefined;

export const isPassive = (state: Follows, now: number): boolean =>
  state.debts.rights !== undefined &&
  state.debts.fresh === undefined &&
  !isMailHeld(state) &&
  readyNotices(state).size === 0 &&
  readyChanges(state, now).length === 0 &&
  namesDue(state.names, now).length === 0;

export const passiveListAt = (state: Follows, now: number): number =>
  isPassive(state, now) ? pausedUntil(state.under) : -Infinity;

export const isRecoveryOpen = (state: Follows): boolean => state.listAsk !== undefined;

export const isListWanted = (state: Follows): boolean =>
  nextList(retryList(state), Infinity) !== undefined;

export const isListWithHost = (state: Follows): boolean =>
  state.hostQuestion !== undefined || state.news.some(({ holds }) => holds === "list");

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
    ? [
        ...followsOfKnownTopics(state).filter(({ topic }) => !kept.includes(topic)),
        ...readyChanges(state, Infinity)
          .filter(({ topic }) => kept.includes(topic))
          .flatMap(upToFollow),
      ]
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
    if (
      changes.length === 0 &&
      notices.size === 0 &&
      state.otherList === undefined &&
      namesDue(state.names, now).length === 0
    )
      return undefined;
  }
  const start = state.debts.start !== undefined;
  const isOfNames = changes.length === 0 && notices.size === 0;
  const due = isOfNames ? namesDue(state.names, now) : [];
  const again = due.length === 0 ? undefined : due;
  const isWhole = lost !== undefined;
  const replaces = start || isWhole ? namesForStart(state.names, isWhole || state.isNew) : again;
  const followed = changes.filter(({ kind }) => kind === "follow").map(({ topic }) => topic);
  return {
    call: state.calls + 1,
    version: state.version,
    sentAt: now,
    ...(state.under.list === undefined ? {} : { over: state.under.list.context_id }),
    savedNews: state.savedNews,
    debts: state.debts,
    start,
    whole: isWhole,
    ...(lost === undefined ? {} : { last_write: lost.lastWrite, came_by: lost.cameBy ?? null }),
    base: lost === undefined ? (state.base ?? null) : lost.base,
    new_session: state.isNew,
    ...(start && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add: [...new Set([...kept, ...followed])],
    remove: changes.filter((word) => word.kind === "unfollow").map((word) => word.topic),
    saved: [...notices.keys()],
    ...(replaces === undefined ? {} : { replaces }),
    notices,
    changes,
  };
}

export function countTries(
  tries: Follows["wordsOut"],
  { changes }: Pick<ListCall, "changes">,
  by: 1 | -1
): Follows["wordsOut"] {
  const next = new Map(tries);
  for (const { id } of changes) next.set(id, (next.get(id) ?? 0) + by);
  return new Map([...next].filter(([, count]) => count > 0));
}

export const withoutTry = (state: Follows, call: ListCall): Follows => ({
  ...state,
  wordsOut: countTries(state.wordsOut, call, -1),
});

/** @internal The next part of a list that was too long, without the one that only names removals in `saved`. */
export function startPart(
  before: Follows,
  { changes, notices }: ListCall,
  now: number
): ReturnType<typeof startList> {
  if (changes.length > 0 || notices.size === 0 || before.split.length === 0) return undefined;
  const next = startList({ ...before, saved: new Map() }, now);
  return next && { ...next, state: { ...next.state, saved: before.saved } };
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

export const endedBy = (state: Follows, removals: readonly TakenOff[]): readonly string[] =>
  removals
    .flatMap(({ topic }) => wordsOnceSaved(state, topic).filter(isOfKnownTopic))
    .map(({ id }) => id);

function heard(
  before: Follows,
  word: Extract<HeartbeatMail, { readonly state: "known" }>
): Follows {
  const state = word.replaces_wanted
    ? { ...before, names: { ...before.names, isAllWanted: true } }
    : before;
  if (state.lostList !== undefined) return state;
  const isAsking = state.hostQuestion !== undefined;
  const named = isAsking ? state : underLog(state, word.log_id);
  if (named !== state) return named;
  const next = isAsking ? state : withNumber(state, word);
  return state.debts.start === undefined && word.replaces_wanted ? signIn(next, "start") : next;
}

export function underLog(state: Follows, log: string): Follows {
  const isOther =
    state.lostList === undefined &&
    state.answeredCall > 0 &&
    state.base !== undefined &&
    state.base.log_id !== log;
  return isOther
    ? signIn({ ...state, askedLogs: new Set([...state.askedLogs, log]) }, "log")
    : state;
}

/** @internal A late copy of a log that the list's answer has not confirmed begins no second sign-in: a heartbeat names a log that is
 * back. */
export const underLiveLog = (state: Follows, log: string): Follows =>
  state.askedLogs.has(log) ? state : underLog(state, log);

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
  const namedAgain = [...told].filter(
    ([topic, one]) => one !== state.told.get(topic) && one.notice <= state.savedNews
  );
  return {
    ...state,
    told: next,
    saved: new Map([
      ...[...state.saved].filter(([topic, notice]) => isOwed(topic, notice)),
      ...namedAgain.map(([topic, { notice }]) => [topic, notice] as const),
    ]),
  };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}
