import type {
  SessionList,
  SessionListBase,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import {
  endedBy,
  type Follows,
  isHostAsked,
  type ListCall,
  owe,
  signIn,
  type TakenList,
  tell,
} from "./follows";
import { newRemovals, stillTold, type ToldRemovals } from "./removals";
import { chain, type PendingChange, withWhole, wordsOnceSaved } from "./session-changes";
import {
  isOfKnownTopic,
  type KnownList,
  listAt,
  listBase,
  listOnceSaved,
  queueNews,
  type SavedList,
  type SessionNews,
  type TakenOff,
  type TopicChange,
  withTopics,
} from "./session-news";
import { projectsBack, queueListNews, takeLacks, takeOtherList } from "./session-projects";
import { heardChanged, holdOwnList, isForeign } from "./session-rights";
import { pause } from "./wait";

type Stored = Extract<SessionListResult, { readonly status: "stored" }>;
type Taken = Stored | Extract<SessionListResult, { readonly status: "changed" }>;

export function takeAnswer(
  state: Follows,
  call: ListCall,
  answer: SessionListResult | "list_too_large",
  now: number,
  random: () => number,
  saving?: number
): Follows {
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  if (answer === "list_too_large") return canSplit(call) ? splitCall(counted(state), call) : state;
  if (answer.status === "ended") return state;
  const { otherList, ...rest } = counted(state);
  if (answer.status === "no_list") return askWhole(takeLacks(rest, answer.lacks), call, saving);
  const isSettled =
    otherList === undefined ||
    call.call > otherList.after ||
    isReached(otherList.listSeq, state.base, answer.list);
  const next = {
    ...rest,
    newestList: answer.list.list_id,
    ...(isSettled ? {} : { otherList }),
  };
  if (answer.status === "stored") return takeStored(next, call, answer, now, random);
  const under = heardChanged(state.under, call.over, answer.context_id, now, random);
  return takeChanged({ ...next, under }, call, answer, now, saving);
}

const canSplit = ({ whole, changes }: ListCall): boolean =>
  !whole && changes.some(({ kind }) => kind === "follow");

/** Whether the list settles the question about a number that a heartbeat named, which belongs to the log of the base. */
function isReached(
  named: bigint | null,
  base: SessionListBase | undefined,
  { log_id, list_seq }: SessionList
): boolean {
  if (base !== undefined && base.log_id !== log_id) return true;
  if (named === null || base === undefined) return false;
  return named === list_seq || (base.list_seq < named && named < list_seq);
}

const isRestore = (call: ListCall): boolean => call.whole && call.base !== null;

function counted(state: Follows): Follows {
  const { open, ...rest } = state;
  return {
    ...rest,
    answeredCall: state.calls,
    trying: new Set(),
    listAnswers: state.listAnswers + 1,
  };
}

function splitCall(state: Follows, call: ListCall): Follows {
  const [word, ...others] = call.changes;
  if (word === undefined || others.length > 0 || word.kind !== "follow")
    return { ...state, split: [...new Set([...state.split, ...call.changes.map(({ id }) => id)])] };
  if (!isLeft(state, word)) return state;
  return queueNews(
    state,
    {
      answered: chain(word).map(({ id }) => id),
      refused: [{ topic: word.topic, reason: "list_too_large" }],
    },
    { holds: "host" }
  );
}

function askWhole(state: Follows, { base, whole }: ListCall, saving?: number): Follows {
  if (whole) return state;
  const { isPastGaps, ...rest } = signIn(state, "start");
  const next: Follows = {
    ...rest,
    lostList: { base, changes: [] },
    ...(base === null ? { hostQuestion: {} } : {}),
    ...(state.isNew ? {} : { listAsk: state.askCount + 1 }),
    askCount: state.askCount + 1,
    news: withoutEnd(state, saving),
  };
  const isEnding = next.news.some(({ news }) => news.listAskIsOver);
  const isBeingMarked = next.news.some(({ news }) => news.listWasAsked);
  if (state.isNew || isBeingMarked || (!isEnding && next.listWasAsked)) return next;
  return queueNews(next, { listWasAsked: true }, { holds: "list" });
}

function takeChanged(
  state: Follows,
  call: ListCall,
  { status, ...other }: Exclude<Taken, Stored>,
  now: number,
  saving?: number
): Follows {
  const { base, whole, start, savedNews } = call;
  const { list } = other;
  const needsSignIn = other.context_id !== state.under.own?.context_id;
  const taken = { ...other, heardAt: now, needsSignIn, savedNews };
  const isOther = base?.log_id !== list.log_id;
  const isLost = base !== null && (isOther ? whole : list.list_seq < base.list_seq);
  const isByMark = !isLost && isOther && start && !whole && state.listWasAsked;
  if (!isLost && !isByMark) return afterList(state, taken, whole && base === null);
  const news = withoutEnd(state, saving);
  return {
    ...state,
    news,
    ...(news.length < state.news.length ? { isPastGaps: true } : {}),
    hostQuestion: { taken, isByMark },
  };
}

/** The queue without an end of the mark, unless the host is writing it already. */
const withoutEnd = (state: Follows, saving?: number): Follows["news"] =>
  state.news.filter(({ id, news }) => !news.listAskIsOver || id === saving);

export function afterList(state: Follows, taken: TakenList, addsBack: boolean): Follows {
  const { list, savedNews } = taken;
  const told = stillTold(state.told, list.taken_off, savedNews, list);
  const removals = newRemovals(told, list.taken_off);
  const news = {
    answered: endedBy(state, removals),
    ...differences(state, list, { told, removals, addsBack }),
    ...listNews(state, told, list),
  };
  const isAddedBack = news.takenOn.some(({ topic }) => !list.topics.includes(topic));
  const isOtherLog = state.base !== undefined && state.base.log_id !== list.log_id;
  const known = holdOther(isOtherLog ? signIn(state, "start") : state, taken);
  return queueListNews(tell(adopt(known, list, false), told, removals, list), news, {
    holds: isAddedBack ? "list" : "host",
  });
}

function holdOther(state: Follows, taken: TakenList): Follows {
  const next = takeOtherList(state, taken);
  if (isForeign(next.under)) return owe(next, "rights");
  if (next.firstList === undefined) return next;
  const { rights, ...debts } = next.debts;
  return { ...next, debts };
}

export function wholeList(state: Follows, words: readonly TopicChange[] | "not-known"): Follows {
  if (!isHostAsked(state))
    return words === "not-known" ? state : { ...state, changes: withWhole(state, words) };
  const { hostQuestion, ...rest } = state;
  const isKnown = words !== "not-known";
  const next: Follows = {
    ...rest,
    ...(isKnown ? { changes: withWhole(state, words) } : {}),
  };
  if (hostQuestion?.taken !== undefined) return afterList(next, hostQuestion.taken, true);
  if (next.lostList === undefined) return next;
  const changes = isKnown
    ? [...next.changes.values()].filter((word) => word.kind === "follow")
    : [];
  const ready: Follows = { ...next, lostList: { ...next.lostList, changes } };
  return isKnown ? ready : queueNews(ready, { followsGone: true }, { holds: "list" });
}

function takeStored(
  state: Follows,
  call: ListCall,
  answer: Stored,
  now: number,
  random: () => number
): Follows {
  const { list } = answer;
  const told = stillTold(state.told, list.taken_off, call.savedNews, list, call.add);
  const removals = newRemovals(told, list.taken_off);
  const adopted = tell(adopt(state, list, true), told, removals, list);
  const { changes, answered, made } = settle(state, call, answer, now, random);
  const news = listNews(state, told, list);
  return queueListNews(
    projectsBack(
      {
        ...adopted,
        under: holdOwnList(state.under, list, call),
        debts: {
          ...(state.debts.start === undefined || state.debts.start === call.debts.start
            ? {}
            : { start: state.debts.start }),
          ...(state.debts.rights === undefined || state.debts.rights === call.debts.rights
            ? {}
            : { rights: state.debts.rights }),
        },
        changes,
        saved: new Set([...adopted.saved].filter((topic) => !call.saved.includes(topic))),
        isNew: false,
        split: state.split.filter((id) => !answered.includes(id)),
      },
      now
    ),
    {
      answered: [...new Set([...answered, ...endedBy(state, removals)])],
      ...(made.length === 0 ? {} : { changes: made }),
      refused: newRefusals(state, call, answer, answered, news.list !== undefined),
      ...differences(state, list, { told, removals, stored: { call, answer } }),
      ...news,
      ...(answer.path_change_saved === undefined
        ? {}
        : { pathChangeSaved: answer.path_change_saved }),
    },
    { holds: "host" }
  );
}

function adopt(state: Follows, list: SessionList, isStored: boolean): Follows {
  const { log_id } = list;
  const base = listBase(listAt(list));
  const { firstList, lostList, ...rest } = state;
  const isFirst = isStored && firstList?.log_id !== log_id;
  return {
    ...rest,
    base,
    ...(isFirst ? { firstList: base } : firstList === undefined ? {} : { firstList }),
  };
}

function settle(
  state: Follows,
  call: ListCall,
  { list, later = { topics: [], retry_after_ms: 0 } }: Stored,
  now: number,
  random: () => number
): {
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly answered: readonly string[];
  readonly made: readonly TopicChange[];
} {
  const changes = new Map(state.changes);
  const answered: string[] = [];
  const made: TopicChange[] = [];
  const until = later.topics.length === 0 ? now : pause(later.retry_after_ms, now, random).until;
  for (const word of call.changes) {
    const current = state.changes.get(word.topic);
    if (!later.topics.includes(word.topic)) {
      const { topic } = word;
      answered.push(
        ...chain(word)
          .map(({ id }) => id)
          .filter((id) => isLeft(state, { topic, id }))
      );
    } else if (current?.id === word.id) changes.set(word.topic, { ...current, until });
  }
  if (!isRestore(call)) return { changes, answered, made };
  for (const topic of later.topics) {
    if (wordsOnceSaved(state, topic).length > 0) continue;
    const open = changes.get(topic);
    const word: TopicChange = { id: `${list.list_id}/${topic}`, topic, kind: "follow" };
    made.push(word);
    changes.set(topic, { ...word, until, before: open === undefined ? [] : chain(open) });
  }
  return { changes, answered, made };
}

function newRefusals(
  state: Follows,
  call: ListCall,
  { refused }: Stored,
  answered: readonly string[],
  isNewList: boolean
): SessionNews["refused"] {
  const own = new Set(
    call.changes.filter(({ id }) => answered.includes(id)).map(({ topic }) => topic)
  );
  const carried = new Set(call.changes.map(({ topic }) => topic));
  const followed = new Set(listOnceSaved(state)?.topics);
  const isToldAlready = (refusal: SessionNews["refused"][number]): boolean =>
    !followed.has(refusal.topic) &&
    state.news.some(({ news }) =>
      news.refused.some(
        ({ topic, reason, instead }) =>
          topic === refusal.topic && reason === refusal.reason && instead === refusal.instead
      )
    );
  return refused.filter(
    (refusal) =>
      own.has(refusal.topic) ||
      ((carried.has(refusal.topic) || (isRestore(call) && isNewList)) && !isToldAlready(refusal))
  );
}

function differences(
  state: Follows,
  list: SessionList,
  {
    told,
    removals,
    stored,
    addsBack = false,
  }: {
    readonly told: ToldRemovals;
    readonly removals: readonly TakenOff[];
    readonly stored?: { readonly call: ListCall; readonly answer: Stored };
    readonly addsBack?: boolean;
  }
): Pick<SessionNews, "takenOff" | "takenOn"> {
  const now = new Set(list.topics);
  const saved = listOnceSaved(state);
  const before = new Set(saved?.topics);
  const own = new Set(
    stored?.call.changes.filter((word) => isLeft(state, word)).map(({ topic }) => topic)
  );
  const removedNow = new Set([...list.taken_off.values()].flat());
  const explained = new Set([
    ...own,
    ...(stored?.answer.refused.map(({ topic }) => topic) ?? []),
    ...(stored?.answer.later?.topics ?? []),
    ...removals.map(({ topic }) => topic),
  ]);
  const isAdding = (topic: string): boolean =>
    wordsOnceSaved(state, topic).at(-1)?.kind === "follow";
  const again = [...(addsBack ? state.changes.keys() : [])]
    .filter(
      (topic) => isAdding(topic) && !now.has(topic) && !told.has(topic) && !removedNow.has(topic)
    )
    .filter((topic) => before.has(topic) || wordsOnceSaved(state, topic).some(isOfKnownTopic));
  const gone = [...before].filter(
    (topic) =>
      !now.has(topic) &&
      !explained.has(topic) &&
      !asksTo(state, "unfollow", topic) &&
      !isAdding(topic)
  );
  const moved = new Set(stored?.answer.added);
  const toldMoves = state.news.flatMap(({ news }) =>
    news.takenOn.filter(({ reason }) => reason === "move").map(({ topic }) => topic)
  );
  for (const topic of [...state.saved, ...toldMoves]) moved.delete(topic);
  const come = [...now].filter(
    (topic) =>
      !removedNow.has(topic) &&
      !told.has(topic) &&
      (moved.has(topic) ||
        ((saved !== undefined || state.told.has(topic)) &&
          !before.has(topic) &&
          !own.has(topic) &&
          !asksTo(state, "follow", topic)))
  );
  return {
    takenOff: [...removals, ...gone.map((topic) => ({ topic, reason: "changed_elsewhere" }))],
    takenOn: [...come, ...again].map((topic) => ({
      topic,
      reason: moved.has(topic) ? "move" : "changed_elsewhere",
    })),
  };
}

/** The list as the host saves it. An older one that still has a topic of which it heard since is saved without it. */
function listNews(
  state: Follows,
  told: ToldRemovals,
  list: SessionList
): Pick<SessionNews, "list"> {
  const { topics, leaves_out: leavesOut } = list;
  const next = withTopics({ topics, leavesOut, at: listAt(list) }, (topic) => !told.has(topic));
  return isSameList(listOnceSaved(state), next) ? {} : { list: next };
}

/** Whether the word still waits for an answer once the host has written all that waits. */
const isLeft = (state: Follows, { topic, id }: Pick<TopicChange, "topic" | "id">): boolean =>
  wordsOnceSaved(state, topic).some((word) => word.id === id);

const asksTo = (state: Follows, kind: TopicChange["kind"], topic: string): boolean =>
  wordsOnceSaved(state, topic).some((word) => word.kind === kind);

function isSameList(a: KnownList | undefined, b: SavedList): boolean {
  const { leavesOut = [] } = b;
  return (
    a?.at !== undefined &&
    a.leavesOut !== undefined &&
    a.at.logId === b.at.logId &&
    a.at.listSeq === b.at.listSeq &&
    a.topics.length === b.topics.length &&
    a.topics.every((topic, at) => topic === b.topics[at]) &&
    a.leavesOut.length === leavesOut.length &&
    a.leavesOut.every((entry, at) => {
      const other = leavesOut[at];
      return (
        other !== undefined &&
        entry.topic === other.topic &&
        entry.what.length === other.what.length &&
        entry.what.every((word, index) => word === other.what[index])
      );
    })
  );
}
