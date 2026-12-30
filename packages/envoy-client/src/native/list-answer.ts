import type {
  SessionList,
  SessionListBase,
  SessionListResult,
} from "@legion/contracts/envoy-native";
import {
  chain,
  type Follows,
  isHostAsked,
  type ListCall,
  type PendingChange,
  signIn,
  withWhole,
} from "./follows";
import {
  isAnswerBeingSaved,
  listAt,
  listBase,
  queueNews,
  type SessionNews,
  type TopicChange,
  unsavedRemovals,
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
  saving?: number
): Follows {
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  if (answer === "list_too_large") return splitCall(counted(state), call);
  if (answer.status === "ended") return state;
  const { otherList, ...rest } = counted(state);
  if (answer.status === "no_list") return askWhole(rest, call, saving);
  const isSettled =
    otherList === undefined ||
    call.call > otherList.after ||
    isReached(otherList.listSeq, state.base, answer.list);
  const next = isSettled ? rest : { ...rest, otherList };
  if (answer.status === "stored") return takeStored(next, call, answer, now, random);
  return takeChanged(next, call, answer);
}

function isReached(
  named: bigint | null,
  base: SessionListBase | undefined,
  { list_seq }: SessionList
): boolean {
  if (named === null || base === undefined) return false;
  return named === list_seq || (base.list_seq < named && named < list_seq);
}

const isRestore = (call: ListCall): boolean => call.whole && call.base !== null;

function counted(state: Follows): Follows {
  const { open, ...rest } = state;
  return {
    ...rest,
    answeredCall: state.calls,
    listAnswers: state.listAnswers + 1,
  };
}

function splitCall(state: Follows, call: ListCall): Follows {
  const [word, ...others] = call.changes;
  if (word === undefined || others.length > 0 || word.kind !== "follow")
    return { ...state, split: [...new Set([...state.split, ...call.changes.map(({ id }) => id)])] };
  if (!isPartOf(state.changes.get(word.topic), word.id) || isAnswerBeingSaved(state, word.id))
    return state;
  return queueNews(state, {
    answered: chain(word).map(({ id }) => id),
    refused: [{ topic: word.topic, reason: "list_too_large" }],
  });
}

function askWhole(state: Follows, { base, topics, whole }: ListCall, saving?: number): Follows {
  if (whole) return state;
  const { isPastGaps, ...rest } = signIn(state, "start");
  const next: Follows = {
    ...rest,
    lostList: { base, topics, changes: [] },
    ...(base === null ? { hostQuestion: {} } : {}),
    ...(state.isNew ? {} : { listAsk: state.askCount + 1 }),
    askCount: state.askCount + 1,
    news: state.news.filter(({ id, news }) => !news.listAskIsOver || id === saving),
  };
  const isEnding = next.news.some(({ news }) => news.listAskIsOver);
  const isBeingMarked = next.news.some(({ news }) => news.listWasAsked);
  if (state.isNew || isBeingMarked || (!isEnding && next.listWasAsked)) return next;
  return queueNews(next, { listWasAsked: true }, { holdsList: true });
}

function needsHost(state: Follows, { base, whole, start }: ListCall, list: SessionList): boolean {
  if (base === null) return start && !whole && state.listWasAsked;
  if (list.log_id === base.log_id) return list.list_seq < base.list_seq;
  return whole || (start && state.listWasAsked);
}

function takeChanged(state: Follows, call: ListCall, { list }: Exclude<Taken, Stored>): Follows {
  if (needsHost(state, call, list)) return { ...state, hostQuestion: { list } };
  return afterList(state, list, call.whole && call.base === null);
}

function afterList(state: Follows, list: SessionList, addsBack: boolean): Follows {
  const news = {
    answered: endedByRemoval(state, list),
    ...differences(state, list, { addsBack }),
    ...listNews(state, list),
  };
  const isAddedBack = news.takenOn.some(({ topic }) => !list.topics.includes(topic));
  const isOtherLog = state.base !== undefined && state.base.log_id !== list.log_id;
  return queueNews(
    adopt(isOtherLog ? signIn(state, "start") : state, list, false),
    news,
    isAddedBack ? { holdsList: true } : {}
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
  if (hostQuestion?.list !== undefined) return afterList(next, hostQuestion.list, true);
  if (next.lostList === undefined) return next;
  const changes = isKnown
    ? [...next.changes.values()].filter((word) => word.kind === "follow")
    : [];
  const ready: Follows = {
    ...next,
    lostList: {
      ...next.lostList,
      topics: changes.map(({ topic }) => topic),
      changes,
    },
  };
  return isKnown ? ready : queueNews(ready, { followsGone: true }, { holdsList: true });
}

function takeStored(
  state: Follows,
  call: ListCall,
  answer: Stored,
  now: number,
  random: () => number
): Follows {
  const adopted = adopt(state, answer.list, true);
  const { changes, answered, made } = settle(state, call, answer, now, random);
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
      saved: new Set([...state.saved].filter((topic) => !call.saved.includes(topic))),
      isNew: false,
      split: state.split.filter((id) => !answered.includes(id)),
    },
    {
      answered: [...new Set([...answered, ...endedByRemoval(state, answer.list)])],
      ...(made.length === 0 ? {} : { changes: made }),
      refused: newRefusals(state, call, answer, answered),
      ...differences(state, answer.list, { stored: { call, answer } }),
      ...listNews(state, answer.list),
      ...(answer.path_change_saved === undefined
        ? {}
        : { pathChangeSaved: answer.path_change_saved }),
    }
  );
}

function adopt(state: Follows, list: SessionList, isStored: boolean): Follows {
  const { log_id, list_seq, list_id } = list;
  const base = listBase(listAt(list));
  const { firstList, lostList, ...rest } = state;
  const isFirst =
    isStored &&
    (firstList === undefined || firstList.log_id !== log_id || list_seq < firstList.list_seq);
  return {
    ...rest,
    base: { ...base, list_id },
    ...(isFirst ? { firstList: base } : firstList === undefined ? {} : { firstList }),
    list,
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
      const ids = chain(word).map(({ id }) => id);
      answered.push(...ids.filter((id) => isPartOf(current, id) && !isAnswerBeingSaved(state, id)));
    } else if (current?.id === word.id) changes.set(word.topic, { ...current, until });
  }
  if (!isRestore(call)) return { changes, answered, made };
  for (const topic of later.topics) {
    const open = changes.get(topic);
    if (open !== undefined && !isAnswerBeingSaved(state, open.id)) continue;
    const word: TopicChange = { id: `${list.list_id}/${topic}`, topic, kind: "follow" };
    made.push(word);
    changes.set(topic, { ...word, until, before: open === undefined ? [] : chain(open) });
  }
  return { changes, answered, made };
}

function endedByRemoval(state: Follows, list: SessionList): readonly string[] {
  return unsavedRemovals(state, list.taken_off).flatMap(({ topic }) => {
    const word = state.changes.get(topic);
    if (word?.kind !== "follow" || !word.wasFollowed) return [];
    return chain(word)
      .map(({ id }) => id)
      .filter((id) => !isAnswerBeingSaved(state, id));
  });
}

function newRefusals(
  state: Follows,
  call: ListCall,
  { list, refused }: Stored,
  answered: readonly string[]
): SessionNews["refused"] {
  const own = new Set(
    call.changes.filter(({ id }) => answered.includes(id)).map(({ topic }) => topic)
  );
  const isNewList = isRestore(call) && !isSameList(state.list, list);
  const isBeingSaved = (refusal: SessionNews["refused"][number]): boolean =>
    state.news.some(({ news }) =>
      news.refused.some(
        ({ topic, reason, instead }) =>
          topic === refusal.topic && reason === refusal.reason && instead === refusal.instead
      )
    );
  return refused.filter(
    (refusal) => own.has(refusal.topic) || (isNewList && !isBeingSaved(refusal))
  );
}

function differences(
  state: Follows,
  list: SessionList,
  {
    stored,
    addsBack = false,
  }: {
    readonly stored?: { readonly call: ListCall; readonly answer: Stored };
    readonly addsBack?: boolean;
  }
): Pick<SessionNews, "takenOff" | "takenOn"> {
  const now = new Set(list.topics);
  const last = state.news.flatMap(({ news }) => news.list ?? []).at(-1) ?? state.savedList;
  const before = new Set(last?.topics);
  const own = new Set(stored?.call.changes.map(({ topic }) => topic));
  const removals = unsavedRemovals(state, list.taken_off);
  const removedNow = new Set([...list.taken_off.values()].flat());
  const explained = new Set([
    ...own,
    ...(stored?.answer.refused.map(({ topic }) => topic) ?? []),
    ...(stored?.answer.later?.topics ?? []),
    ...removals.map(({ topic }) => topic),
    ...state.saved,
    ...state.news.flatMap(({ news }) => news.takenOff.map(({ topic }) => topic)),
  ]);
  const told = new Set(state.news.flatMap(({ news }) => news.takenOn.map(({ topic }) => topic)));
  const again = [...(addsBack ? state.changes : [])]
    .filter(
      ([topic, word]) =>
        word.kind === "follow" && !now.has(topic) && !told.has(topic) && !removedNow.has(topic)
    )
    .filter(([topic, word]) => before.has(topic) || chain(word).some((one) => one.wasFollowed))
    .map(([topic]) => topic);
  const isAdding = (topic: string): boolean => {
    const word = state.changes.get(topic);
    return word?.kind === "follow" && !isAnswerBeingSaved(state, word.id);
  };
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
      (moved.has(topic) ||
        (last !== undefined &&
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

function listNews(state: Follows, list: SessionList): Pick<SessionNews, "list"> {
  if (isSameList(state.list, list)) return {};
  const { topics, leaves_out: leavesOut } = list;
  return { list: { topics, leavesOut, at: listAt(list) } };
}

const isPartOf = (word: PendingChange | undefined, id: string): boolean =>
  word !== undefined && chain(word).some((one) => one.id === id);

function asksTo(state: Follows, kind: TopicChange["kind"], topic: string): boolean {
  const word = state.changes.get(topic);
  return (
    word !== undefined &&
    chain(word).some((one) => one.kind === kind && !isAnswerBeingSaved(state, one.id))
  );
}

function isSameList(a: SessionList | undefined, b: SessionList): boolean {
  return (
    a !== undefined &&
    a.log_id === b.log_id &&
    a.list_seq === b.list_seq &&
    a.topics.length === b.topics.length &&
    a.topics.every((topic, at) => topic === b.topics[at]) &&
    a.leaves_out.length === b.leaves_out.length &&
    a.leaves_out.every((entry, at) => {
      const other = b.leaves_out[at];
      return (
        other !== undefined &&
        entry.topic === other.topic &&
        entry.what.length === other.what.length &&
        entry.what.every((word, index) => word === other.what[index])
      );
    })
  );
}
