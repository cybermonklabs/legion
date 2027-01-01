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
  isRecoveryOpen,
  type ListCall,
  type ListDebts,
  owe,
  paysFresh,
  paysSignIn,
  signIn,
  type TakenList,
  tell,
  withoutTopics,
} from "./follows";
import { keepRights, settleWords } from "./lost-projects";
import { isNamedByOther, newRemovals, stillTold, type ToldRemovals } from "./removals";
import { namesAnswered, newLeftOut } from "./replaced-names";
import { chain, ownFollow, type PendingChange, withWhole, wordsOnceSaved } from "./session-changes";
import { isOwnName } from "./session-names";
import {
  isMarkedAfter,
  isOfKnownTopic,
  isSameBase,
  type ListAt,
  listAt,
  listBase,
  listOnceSaved,
  type NewsEntry,
  queueNews,
  type SavedList,
  type SessionGap,
  type SessionNews,
  type TakenOff,
  type TopicChange,
  toldOn,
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
  if (answer.status === "no_list")
    return askWhole(takeLacks(rest, answer.lacks), call, answer, saving);
  const isSettled =
    otherList === undefined ||
    call.call > otherList.after ||
    isReached(otherList, state.base, answer.list);
  const next = { ...withNamed(rest, call, answer), ...(isSettled ? {} : { otherList }) };
  if (answer.status === "stored") return takeStored(next, call, answer, now, random);
  const under = heardChanged(state.under, call.over, answer.context_id, now, random);
  return takeChanged({ ...next, under }, call, answer, now, saving);
}

export function withNamed(
  state: Follows,
  { call }: ListCall,
  answer: SessionListResult | "list_too_large"
): Follows {
  if (answer === "list_too_large" || !("list" in answer)) return state;
  if (call <= (state.newestList?.call ?? 0)) return state;
  return { ...state, newestList: { id: answer.list.list_id, call } };
}

function isReached(
  { listSeq: named, write }: NonNullable<Follows["otherList"]>,
  base: SessionListBase | undefined,
  list: SessionList
): boolean {
  if (base?.log_id !== list.log_id || named === null) return true;
  if (named === list.list_seq) return write === list.write;
  return base.list_seq <= named && named < list.list_seq;
}

function counted(state: Follows, call: ListCall): Follows {
  const { open, ...rest } = state;
  return {
    ...rest,
    answeredCall: state.calls,
    changedCall: state.calls,
    trying: new Set(),
    wordsOut: countTries(state.wordsOut, call, -1),
  };
}

function partsOf({ changes, notices }: ListCall): readonly (readonly string[])[] {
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
  const next = { ...counted(state, call), changedCall: state.changedCall };
  if (parts.length === 0 && call.notices.size > 1)
    return { ...next, mostNotices: Math.ceil(call.notices.size / 2) };
  const isAlone = parts.length === 1 && call.notices.size === 0;
  if (call.whole || word === undefined || (isAlone && word.kind === "unfollow")) return state;
  if (!isAlone) {
    const isApart = call.notices.size > 0;
    return { ...next, split: [...parts.map((ids) => ({ ids, isApart })), ...state.split] };
  }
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

function askWhole(
  state: Follows,
  { base }: ListCall,
  { last_write: lastWrite, came_by: cameBy }: Extract<SessionListResult, { status: "no_list" }>,
  saving: number | undefined
): Follows {
  const { lostList } = state;
  const lost = { base, lastWrite, ...(cameBy === undefined ? {} : { cameBy }) };
  if (lostList !== undefined)
    return lostList.cameBy === cameBy
      ? { ...state, lostList: { ...lostList, lastWrite } }
      : { ...state, lostList: lost, hostQuestion: {} };
  const { isPastGaps, owesKnewList, ...rest } = signIn(state, "start");
  const isKnown = lastWrite !== null;
  const knew = owesKnewList && (isKnown || !state.isNew) ? { knewList: isKnown } : {};
  const next: Follows = {
    ...rest,
    lostList: lost,
    ...(base === null || comparable(state, cameBy) === undefined ? { hostQuestion: {} } : {}),
    ...(state.isNew ? {} : { listAsk: state.askCount + 1 }),
    askCount: state.askCount + 1,
    news: withoutEnd(state, saving),
  };
  const isMarked = next.news.reduce(
    (stands, { news }) => isMarkedAfter(stands, news),
    next.listWasAsked
  );
  const mark = state.isNew || isMarked ? {} : { listWasAsked: true as const };
  return queueNews(next, { ...knew, ...mark }, { holds: "list" });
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
  if (state.lostList?.given !== undefined && state.lostList.cameBy === list.came_by)
    return afterList(state, taken, true);
  const isOtherLog = base?.log_id !== list.log_id;
  const isLower = base !== null && !isOtherLog && list.list_seq < base.list_seq;
  const isByMark = start && !whole && state.listWasAsked && !isLower;
  const at = listOnceSaved(state)?.at;
  const isUnproved = isOtherLog || (at !== undefined && at.cameBy !== list.came_by);
  if (!isLower && !((whole || isByMark) && isUnproved)) return afterList(state, taken, false);
  return { ...state, news: withoutEnd(state, saving), hostQuestion: { taken, isByMark } };
}

const withoutEnd = (state: Follows, saving: number | undefined): Follows["news"] =>
  state.news.filter(({ id, news }) => !news.listAskIsOver || id === saving);

export function afterList(state: Follows, taken: TakenList, addsBack: boolean): Follows {
  const { list } = taken;
  const told = stillTold(state, list, taken);
  const removals = newRemovals(told, list.taken_off);
  const heard = differences(state, list, { told, removals, addsBack });
  const { owesKnewList } = state;
  const news = {
    answered: endedBy(state, removals),
    ...(owesKnewList ? { knewList: true } : {}),
    ...heard,
    ...listNews(state, { told, removals, ...heard }, list),
  };
  const isAddedBack = news.takenOn.some(({ topic }) => !list.topics.includes(topic));
  const isOtherLog = state.base !== undefined && state.base.log_id !== list.log_id;
  const known = holdOther(isOtherLog ? signIn(state, "start") : state, taken);
  const next = tell(adopt(known, list, known.firstList), told, removals, list, taken);
  return queueList(next, news, {
    gap: lossOf(state, taken),
    holds: isAddedBack || owesKnewList ? "list" : "host",
  });
}

function lossOf(
  state: Follows,
  { gap, list }: Pick<Taken, "gap" | "list">
): SessionGap | undefined {
  const at = listOnceSaved(state)?.at;
  if (gap === undefined || (at !== undefined && isSameBase(listBase(at), list))) return undefined;
  return isRecoveryOpen(state) ? { ...gap, followsSlept: true } : gap;
}

function queueList(
  state: Follows,
  news: Partial<SessionNews>,
  { gap, holds }: { readonly gap: SessionGap | undefined } & Pick<NewsEntry, "holds">
): Follows {
  return gap === undefined
    ? queueListNews(state, news, { holds })
    : queueListNews(state, { ...news, gap }, { holds, endsAsk: state.listAsk });
}

function holdOther(state: Follows, taken: TakenList): Follows {
  const next = { ...takeOtherList(state, taken), under: holdOtherList(state.under, taken) };
  if (isForeign(next.under)) return owe(next, "rights");
  if (next.firstList === undefined) return next;
  const { rights, ...debts } = next.debts;
  return { ...next, debts };
}

export function wholeList(state: Follows, words: readonly TopicChange[] | "not-known"): Follows {
  const isKnown = words !== "not-known";
  if (!isKnown && !isHostAsked(state)) return state;
  const topics = isKnown ? words.map(({ topic }) => topic) : [];
  const named: Follows = {
    ...state,
    ...(isKnown ? withWhole(state, words) : {}),
    refusals: withoutTopics(state.refusals, topics),
  };
  if (!isHostAsked(state)) return named;
  const { hostQuestion, ...next } = named;
  if (hostQuestion?.taken !== undefined) return afterList(next, hostQuestion.taken, isKnown);
  if (next.lostList === undefined) return next;
  if (isKnown) {
    const given = [...next.changes.values()].filter((word) => word.kind === "follow");
    return { ...next, lostList: { ...next.lostList, given } };
  }
  return queueNews(
    { ...next, lostList: { ...next.lostList, given: [], isGone: true } },
    { followsGone: true },
    { holds: "list" }
  );
}

function takeStored(
  state: Follows,
  call: ListCall,
  answer: Stored,
  now: number,
  random: () => number
): Follows {
  const { list, added } = answer;
  const told = stillTold(state, list, call, call.add);
  const removals = newRemovals(told, list.taken_off);
  const { own } = state.under;
  const isFresh = paysFresh(state, call);
  const { firstList } = state;
  const isFirst =
    firstList?.log_id !== list.log_id || (isFresh && list.list_seq > firstList.list_seq);
  const first = isFirst ? listBase(listAt(list)) : firstList;
  const adopted = tell(adopt(state, list, first), told, removals, list, call);
  const settled = isFresh && own ? settleWords(state.projects, own.rights, now) : state.projects;
  const { changes, answered, made } = settle(state, call, answer, now, random);
  const stored = { call, answer };
  const heard = differences(state, list, { told, removals, stored });
  const news = listNews(state, { told, removals, stored, ...heard }, list);
  const { names, news: replaced } = namesAnswered(
    adopted.names,
    call,
    answer.replaced,
    now,
    random
  );
  const next = queueList(
    projectsBack(
      {
        ...adopted,
        under: holdOwnList(state.under, list, call),
        debts: debtsAfter(state, call),
        projects: own ? keepRights(settled, own.rights, now) : settled,
        changes,
        saved: new Map(
          [...adopted.saved].filter(
            ([topic, notice]) =>
              (told.has(topic) || !added.includes(topic)) &&
              (call.notices.get(topic) !== notice || isNamedByOther(told.get(topic), list))
          )
        ),
        refusals: new Map([
          ...withoutTopics(adopted.refusals, [...added, ...(answer.later?.topics ?? [])]),
          ...answer.refused.map((refusal) => [refusal.topic, refusal] as const),
        ]),
        names,
        isNew: false,
      },
      own,
      now
    ),
    {
      answered: [...new Set([...answered, ...endedBy(state, removals)])],
      ...(made.length === 0 ? {} : { changes: made }),
      refused: newRefusals(state, call, answer, answered),
      ...heard,
      ...news,
      ...(replaced.length === 0 ? {} : { replaced }),
      ...(answer.path_change_saved === undefined
        ? {}
        : { pathChangeSaved: answer.path_change_saved }),
    },
    { gap: lossOf(state, answer), holds: "host" }
  );
  return names.isAllWanted && next.debts.start === undefined ? signIn(next, "start") : next;
}

function debtsAfter(state: Follows, call: ListCall): ListDebts {
  const { start, fresh } = state.debts;
  return {
    ...(paysSignIn(state, call) ? {} : { start }),
    ...(fresh === undefined || paysFresh(state, call) ? {} : { fresh }),
  };
}

function adopt(state: Follows, list: SessionList, first: SessionListBase | undefined): Follows {
  const { log_id } = list;
  const base = listBase(listAt(list));
  const { firstList, lostList, owesKnewList, ...rest } = state;
  const leftOut = newLeftOut(state.names, list);
  return {
    ...rest,
    ...(leftOut === undefined ? {} : { names: { ...state.names, leftOut } }),
    wordsOut: new Map(),
    askedLogs: new Set([...state.askedLogs].filter((log) => log !== log_id)),
    refusals: withoutTopics(state.refusals, list.topics),
    base,
    ...(first === undefined ? {} : { firstList: first }),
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
    const word = ownFollow(list.list_id, topic);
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
  return refused.filter(({ topic, reason, instead }) => {
    const told = state.refusals.get(topic);
    return own.has(topic) || told?.reason !== reason || told.instead !== instead;
  });
}

function comparable(state: Follows, stay: bigint | undefined): readonly string[] | undefined {
  const { lostList } = state;
  if (lostList?.isGone && lostList.cameBy === stay) return [];
  const saved = listOnceSaved(state);
  return saved?.at.cameBy === stay ? saved?.topics : undefined;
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
  const known = comparable(state, list.came_by);
  const before = new Set(known);
  const savedList = listOnceSaved(state);
  const saved = new Set(savedList?.topics);
  const untold = new Set(savedList?.at.untold);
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
  const promised = [...toldOn(state)].filter((topic) => saved.has(topic));
  const gone = [...new Set([...before, ...promised])].filter(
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
      (moved.has(topic)
        ? !saved.has(topic) || untold.has(topic)
        : !before.has(topic) &&
          (known !== undefined || state.told.has(topic)) &&
          !own.has(topic) &&
          !asksTo(state, "follow", topic))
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

interface Heard extends Pick<SessionNews, "takenOn"> {
  readonly told: ToldRemovals;
  readonly removals: readonly TakenOff[];
  readonly stored?: { readonly call: ListCall; readonly answer: Stored };
}

function untoldTopics(
  state: Follows,
  { told, takenOn, stored }: Heard,
  { topics, came_by }: SessionList
): Pick<ListAt, "untold"> {
  if (came_by === undefined || stored?.answer.path_change_saved !== undefined) return {};
  const saved = listOnceSaved(state);
  const heard = new Set([
    ...told.keys(),
    ...takenOn.map(({ topic }) => topic),
    ...(stored?.call.add ?? []),
  ]);
  const untold = topics
    .filter((topic) => saved?.at.untold?.includes(topic) || !saved?.topics.includes(topic))
    .filter((topic) => !heard.has(topic) && !asksTo(state, "follow", topic))
    .filter((topic) => !isOwnName(state.session, topic));
  return untold.length === 0 ? {} : { untold };
}

function listNews(
  state: Follows,
  heard: Heard,
  list: SessionList
): Pick<SessionNews, "list" | "leftOut"> {
  const { topics, leaves_out: leavesOut } = list;
  const leftOut = newLeftOut(state.names, list);
  const off = new Set([...heard.told.keys(), ...heard.removals.map(({ topic }) => topic)]);
  const at = { ...listAt(list), ...untoldTopics(state, heard, list) };
  const next = withTopics({ topics, leavesOut, at }, (topic) => !off.has(topic));
  return {
    ...(isSameList(listOnceSaved(state), next) ? {} : { list: next }),
    ...(leftOut === undefined ? {} : { leftOut }),
  };
}

const isLeft = (state: Follows, { topic, id }: Pick<TopicChange, "topic" | "id">): boolean =>
  wordsOnceSaved(state, topic).some((word) => word.id === id);

const asksTo = (state: Follows, kind: TopicChange["kind"], topic: string): boolean =>
  wordsOnceSaved(state, topic).some(
    (word, at, { length }) =>
      word.kind === kind && (at === length - 1 || state.wordsOut.has(word.id))
  );

function isSameList(a: SavedList | undefined, b: SavedList): boolean {
  const textOf = ({ topics, leavesOut }: SavedList) => JSON.stringify([topics, leavesOut]);
  return (
    a !== undefined &&
    isSameBase(listBase(a.at), listBase(b.at)) &&
    a.at.cameBy === b.at.cameBy &&
    textOf(a) === textOf(b)
  );
}
