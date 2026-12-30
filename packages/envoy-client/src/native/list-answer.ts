import type {
  SessionList,
  SessionListBase,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import {
  chain,
  endedBy,
  type Follows,
  isHostAsked,
  type ListCall,
  type PendingChange,
  signIn,
  type TakenList,
  tell,
  withWhole,
  wordsOnceSaved,
} from "./follows";
import { newRemovals, stillTold, type ToldRemovals } from "./removals";
import { isOwnName } from "./session-names";
import {
  isOfKnownTopic,
  type KnownList,
  listAt,
  listBase,
  listOnceSaved,
  movedBy,
  queueNews,
  type SavedList,
  type SessionNews,
  type TakenOff,
  type TopicChange,
  withTopics,
} from "./session-news";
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
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  if (answer === "list_too_large") return takeTooLarge(state, call);
  if (answer.status === "ended") return state;
  const { otherList, ...rest } = counted(state);
  if (answer.status === "no_list") return askWhole(rest, call, saving);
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
  return takeChanged(next, call, answer, saving);
}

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
  const isAlone = parts.length === 1 && call.notices.size === 0;
  if (call.whole || word === undefined || (isAlone && word.kind === "unfollow")) return state;
  const next = counted(state);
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
  { list }: Exclude<Taken, Stored>,
  saving: number | undefined
): Follows {
  const { base, whole, start, savedNews } = call;
  const taken = { list, savedNews };
  const isOther = base?.log_id !== list.log_id;
  const isLost = base !== null && (isOther ? whole : list.list_seq < base.list_seq);
  const isByMark = !isLost && isOther && start && !whole && state.listWasAsked;
  if (!isLost && !isByMark) return afterList(state, taken, whole && base === null);
  return { ...state, news: withoutEnd(state, saving), hostQuestion: { taken, isByMark } };
}

/** The queue without an end of the mark, unless the host is writing it already. */
const withoutEnd = (state: Follows, saving: number | undefined): Follows["news"] =>
  state.news.filter(({ id, news }) => !news.listAskIsOver || id === saving);

export function afterList(
  state: Follows,
  { list, savedNews }: TakenList,
  addsBack: boolean
): Follows {
  const told = stillTold(state.told, list, savedNews);
  const removals = newRemovals(told, list.taken_off);
  const news = {
    answered: endedBy(state, removals),
    ...differences(state, list, { told, removals, addsBack }),
    ...listNews(state, told, list),
  };
  const isAddedBack = news.takenOn.some(({ topic }) => !list.topics.includes(topic));
  const isOtherLog = state.base !== undefined && state.base.log_id !== list.log_id;
  return queueNews(
    tell(adopt(isOtherLog ? signIn(state, "start") : state, list, false), told, removals, list),
    news,
    { holds: isAddedBack ? "list" : "host" }
  );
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
  const told = stillTold(state.told, list, call.savedNews, call.add);
  const removals = newRemovals(told, list.taken_off);
  const adopted = tell(adopt(state, list, true), told, removals, list);
  const { changes, answered, made } = settle(state, call, answer, now, random);
  const news = listNews(state, told, list);
  return queueNews(
    {
      ...adopted,
      debts: {
        ...(state.debts.start === undefined || state.debts.start === call.debts.start
          ? {}
          : { start: state.debts.start }),
        ...(state.debts.rights === undefined || state.debts.rights === call.debts.rights
          ? {}
          : { rights: state.debts.rights }),
      },
      changes,
      saved: new Map(
        [...adopted.saved].filter(
          ([topic, { notice }]) => call.notices.get(topic)?.notice !== notice
        )
      ),
      isNew: false,
    },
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
    const { topic } = word;
    if (later.topics.includes(topic)) continue;
    answered.push(
      ...chain(word)
        .map(({ id }) => id)
        .filter((id) => isLeft(state, { topic, id }))
    );
  }
  const known = listOnceSaved(state)?.topics ?? [];
  for (const topic of later.topics) {
    const open = changes.get(topic);
    if (open?.kind === "follow") changes.set(topic, { ...open, until });
    if (!known.includes(topic) || wordsOnceSaved(state, topic).length > 0) continue;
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
    .filter((topic) => isAdding(topic) && !now.has(topic) && !removedNow.has(topic))
    .filter((topic) => before.has(topic) || wordsOnceSaved(state, topic).some(isOfKnownTopic));
  const gone = [...before].filter(
    (topic) =>
      !now.has(topic) &&
      !explained.has(topic) &&
      !asksTo(state, "unfollow", topic) &&
      !isAdding(topic)
  );
  const moved = new Set(stored?.answer.added);
  const savedMoves = [...state.saved].filter(([, { isMove }]) => isMove).map(([topic]) => topic);
  for (const topic of [...savedMoves, ...state.news.flatMap(({ news }) => movedBy(news))])
    moved.delete(topic);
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
