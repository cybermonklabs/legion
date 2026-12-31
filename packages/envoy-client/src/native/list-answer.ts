import type {
  SessionList,
  SessionListBase,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import {
  countTries,
  endedBy,
  type Follows,
  isHostAsked,
  type ListCall,
  owe,
  signIn,
  type TakenList,
  tell,
} from "./follows";
import { isNamedByOther, newRemovals, stillTold, type ToldRemovals } from "./removals";
import { chain, type PendingChange, withWhole, wordsOnceSaved } from "./session-changes";
import { isOwnName } from "./session-names";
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
import { heardChanged, holdOtherList, holdOwnList, isForeign } from "./session-rights";
import { pause } from "./wait";

type Stored = Extract<SessionListResult, { readonly status: "stored" }>;
type Taken = Stored | Extract<SessionListResult, { readonly status: "changed" }>;

export function takeAnswer(
  state: Follows,
  call: ListCall,
  answer: SessionListResult | "list_too_large",
  now: number,
  random: () => number,
  saving: number | undefined
): Follows {
  if (state.endIsOut) return state;
  if (call.call <= state.answeredCall || call.version !== state.version)
    return withNamed(state, call, answer);
  if (answer === "list_too_large") return takeTooLarge(state, call);
  if (answer.status === "ended") return state;
  const { otherList, ...rest } = counted(state, call);
  if (answer.status === "no_list") return askWhole(takeLacks(rest, answer.lacks), call, saving);
  const isSettled =
    otherList === undefined ||
    call.call > otherList.after ||
    isReached(otherList.listSeq, state.base, answer.list);
  const next = { ...withNamed(rest, call, answer), ...(isSettled ? {} : { otherList }) };
  if (answer.status === "stored") return takeStored(next, call, answer, now, random);
  const under = heardChanged(state.under, call.over, answer.context_id, now, random);
  return takeChanged({ ...next, under }, call, answer, now, saving);
}

/** The end of the session names the list of the newest call that an answer named, also where nothing else in it counts. */
export function withNamed(
  state: Follows,
  { call }: ListCall,
  answer: SessionListResult | "list_too_large"
): Follows {
  if (answer === "list_too_large" || !("list" in answer)) return state;
  if (call <= (state.newestList?.call ?? 0)) return state;
  return { ...state, newestList: { id: answer.list.list_id, call } };
}

/** Whether the list settles the question about a number that a heartbeat named, which belongs to the log of the base. */
function isReached(
  named: bigint | null,
  base: SessionListBase | undefined,
  { log_id, list_seq }: SessionList
): boolean {
  if (base?.log_id !== log_id) return true;
  return named === null || named === list_seq || (base.list_seq < named && named < list_seq);
}

function counted(state: Follows, call: ListCall): Follows {
  const { open, ...rest } = state;
  return {
    ...rest,
    answeredCall: state.calls,
    trying: new Set(),
    wordsOut: countTries(state.wordsOut, call, -1),
  };
}

/** The ends first, since they make room, and each follow alone. Ends that were alone already go out in halves. */
function partsOf({ changes, notices }: ListCall): Follows["split"] {
  const idsOf = (kind: TopicChange["kind"]) =>
    changes.filter((word) => word.kind === kind).map(({ id }) => id);
  const ends = idsOf("unfollow");
  const follows = idsOf("follow").map((id) => [id]);
  const isMixed = follows.length > 0 || notices.size > 0;
  const first = isMixed ? ends.length : Math.ceil(ends.length / 2);
  return [ends.slice(0, first), ends.slice(first), ...follows].filter(({ length }) => length > 0);
}

function takeTooLarge(state: Follows, call: ListCall): Follows {
  const [word] = call.changes;
  const parts = partsOf(call);
  if (parts.length === 0 && call.notices.size > 1)
    return { ...counted(state, call), mostNotices: Math.ceil(call.notices.size / 2) };
  const isAlone = parts.length === 1 && call.notices.size === 0;
  if (call.whole || word === undefined || (isAlone && word.kind === "unfollow")) return state;
  const next = counted(state, call);
  if (!isAlone) return { ...next, split: [...parts, ...state.split] };
  if (!isLeft(state, word)) return next;
  return queueNews(
    next,
    {
      answered: chain(word).map(({ id }) => id),
      refused: [{ topic: word.topic, reason: "list_too_large" }],
    },
    { holds: "host" }
  );
}

function askWhole(state: Follows, { base, whole }: ListCall, saving: number | undefined): Follows {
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
  saving: number | undefined
): Follows {
  const { base, whole, start, savedNews } = call;
  const { list } = other;
  const { own } = state.under;
  const taken = { ...other, heardAt: now, own, savedNews, call: call.call };
  const isOther = base?.log_id !== list.log_id;
  const isLost = base !== null && (isOther ? whole : list.list_seq < base.list_seq);
  const isByMark = isOther && start && !whole && state.listWasAsked;
  if (!isLost && !isByMark) return afterList(state, taken, whole && base === null);
  return { ...state, news: withoutEnd(state, saving), hostQuestion: { taken, isByMark } };
}

/** The queue without an end of the mark, unless the host is writing it already. */
const withoutEnd = (state: Follows, saving: number | undefined): Follows["news"] =>
  state.news.filter(({ id, news }) => !news.listAskIsOver || id === saving);

export function afterList(state: Follows, taken: TakenList, addsBack: boolean): Follows {
  const { list } = taken;
  const told = stillTold(state, list, taken);
  const removals = newRemovals(told, list.taken_off);
  const news = {
    answered: endedBy(state, removals),
    ...differences(state, list, { told, removals, addsBack }),
    ...listNews(state, { told, removals }, list),
  };
  const isAddedBack = news.takenOn.some(({ topic }) => !list.topics.includes(topic));
  const isOtherLog = state.base !== undefined && state.base.log_id !== list.log_id;
  const known = holdOther(isOtherLog ? signIn(state, "start") : state, taken);
  return queueListNews(tell(adopt(known, list, false), told, removals, list, taken), news, {
    holds: isAddedBack ? "list" : "host",
  });
}

function holdOther(state: Follows, taken: TakenList): Follows {
  const next = { ...takeOtherList(state, taken), under: holdOtherList(state.under, taken) };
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
  if (hostQuestion?.taken !== undefined) return afterList(next, hostQuestion.taken, isKnown);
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
  const told = stillTold(state, list, call, call.add);
  const removals = newRemovals(told, list.taken_off);
  const adopted = tell(adopt(state, list, true), told, removals, list, call);
  const { changes, answered, made } = settle(state, call, answer, now, random);
  const news = listNews(state, { told, removals }, list);
  return queueListNews(
    projectsBack(
      {
        ...adopted,
        under: holdOwnList(state.under, list, call),
        debts:
          state.debts.start === undefined || state.debts.start === call.debts.start
            ? {}
            : { start: state.debts.start },
        changes,
        saved: new Map(
          [...adopted.saved].filter(
            ([topic, { notice }]) =>
              call.notices.get(topic)?.notice !== notice || isNamedByOther(told.get(topic), list)
          )
        ),
        isNew: false,
      },
      state.under.own,
      now
    ),
    {
      answered: [...new Set([...answered, ...endedBy(state, removals)])],
      ...(made.length === 0 ? {} : { changes: made }),
      refused: newRefusals(state, call, answer, answered),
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
    wordsOut: new Map(),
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
    const { topic } = word;
    if (later.topics.includes(topic)) continue;
    answered.push(
      ...chain(word)
        .map(({ id }) => id)
        .filter((id) => isLeft(state, { topic, id }))
    );
  }
  const known = listOnceSaved(state)?.topics ?? [];
  const isOver = (topic: string): boolean => call.add.includes(topic) && !known.includes(topic);
  for (const topic of later.topics) {
    const open = changes.get(topic);
    if (open?.kind === "follow")
      changes.set(topic, { ...open, until: Math.max(until, open.until ?? until) });
    if (isOver(topic) || wordsOnceSaved(state, topic).length > 0) continue;
    const word: TopicChange = { id: `${list.list_id}/${topic}`, topic, kind: "follow" };
    made.push(word);
    changes.set(topic, { ...word, until, before: [] });
  }
  return { changes, answered, made };
}

function newRefusals(
  state: Follows,
  call: ListCall,
  { refused }: Stored,
  answered: readonly string[]
): SessionNews["refused"] {
  const own = new Set(
    call.changes.filter(({ id }) => answered.includes(id)).map(({ topic }) => topic)
  );
  const followed = new Set(listOnceSaved(state)?.topics);
  const isToldAlready = (refusal: SessionNews["refused"][number]): boolean =>
    !followed.has(refusal.topic) &&
    state.news.some(({ news }) =>
      news.refused.some(
        ({ topic, reason, instead }) =>
          topic === refusal.topic && reason === refusal.reason && instead === refusal.instead
      )
    );
  return refused.filter((refusal) => own.has(refusal.topic) || !isToldAlready(refusal));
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
    .filter((topic) => isAdding(topic) && !now.has(topic) && !removedNow.has(topic))
    .filter((topic) => before.has(topic) || wordsOnceSaved(state, topic).some(isOfKnownTopic));
  const gone = [...before].filter(
    (topic) =>
      !now.has(topic) &&
      !explained.has(topic) &&
      !asksTo(state, "unfollow", topic) &&
      !again.includes(topic)
  );
  const moved = new Set(stored?.answer.added);
  const come = [...now].filter(
    (topic) =>
      !told.has(topic) &&
      !before.has(topic) &&
      (moved.has(topic) ||
        ((saved !== undefined || state.told.has(topic)) &&
          !own.has(topic) &&
          !asksTo(state, "follow", topic)))
  );
  const isForeign = (topic: string): boolean => !isOwnName(state.session, topic);
  return {
    takenOff: [
      ...removals,
      ...gone.filter(isForeign).map((topic) => ({ topic, reason: "changed_elsewhere" })),
    ],
    takenOn: [...come, ...again].filter(isForeign).map((topic) => ({
      topic,
      reason: moved.has(topic) ? "move" : "changed_elsewhere",
    })),
  };
}

/** The list as the host saves it: without each topic that it hears was taken off, also where this very list has it. */
function listNews(
  state: Follows,
  { told, removals }: { readonly told: ToldRemovals; readonly removals: readonly TakenOff[] },
  list: SessionList
): Pick<SessionNews, "list"> {
  const { topics, leaves_out: leavesOut } = list;
  const off = new Set([...told.keys(), ...removals.map(({ topic }) => topic)]);
  const next = withTopics({ topics, leavesOut, at: listAt(list) }, (topic) => !off.has(topic));
  return isSameList(listOnceSaved(state), next) ? {} : { list: next };
}

/** Whether the word still waits for an answer once the host has written all that waits. */
const isLeft = (state: Follows, { topic, id }: Pick<TopicChange, "topic" | "id">): boolean =>
  wordsOnceSaved(state, topic).some((word) => word.id === id);

const asksTo = (state: Follows, kind: TopicChange["kind"], topic: string): boolean =>
  wordsOnceSaved(state, topic).some(
    (word, at, { length }) =>
      word.kind === kind && (at === length - 1 || state.wordsOut.has(word.id))
  );

function isSameList(a: KnownList | undefined, b: SavedList): boolean {
  const textOf = ({ topics, leavesOut }: SavedList) => JSON.stringify([topics, leavesOut]);
  return (
    a?.at !== undefined &&
    a.at.logId === b.at.logId &&
    a.at.listSeq === b.at.listSeq &&
    textOf(a) === textOf(b)
  );
}
