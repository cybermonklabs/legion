import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import type { Follows, ListCall } from "./follows";
import { chain, type PendingChange, withWhole } from "./session-changes";
import {
  isAnswerBeingSaved,
  listAt,
  listBase,
  queueNews,
  type SessionNews,
  type TopicChange,
  unsavedRemovals,
} from "./session-news";
import { projectsBack, queueListNews, takeListWord } from "./session-projects";
import { takeOwnList } from "./session-rights";
import { pause } from "./wait";

type Stored = Extract<SessionListResult, { readonly status: "stored" }>;
type Taken = Stored | Extract<SessionListResult, { readonly status: "changed" }>;

export function takeAnswer(
  state: Follows,
  call: ListCall,
  answer: SessionListResult | "list_too_large",
  now: number,
  random: () => number
): Follows {
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  if (answer === "list_too_large") return splitCall(counted(state, call), call);
  if (answer.status === "ended") return state;
  const { otherList, ...rest } = counted(state, call);
  const known =
    otherList !== undefined && call.call <= otherList.after ? { ...rest, otherList } : rest;
  const next = takeListWord(known, call.over, answer, now, random);
  const isKnown = next.due === "whole" && !call.whole;
  if (answer.status === "no_list") return isKnown ? next : askWhole(next, call);
  if (answer.status === "stored") return takeStored(state, next, call, answer, now, random);
  return takeChanged(state, next, call, answer);
}

const isRestore = (call: ListCall): boolean => call.whole && call.base !== null;

function counted(state: Follows, call: ListCall): Follows {
  const { open, ...rest } = state;
  return {
    ...rest,
    ...(open !== undefined && open.call > call.call ? { open } : {}),
    answeredCall: call.call,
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

const isAskMarked = (state: Follows): boolean =>
  state.listWasAsked && !state.news.some(({ news }) => news.listAskIsOver);

function askWhole(state: Follows, { base, topics }: ListCall): Follows {
  if (base !== null) {
    const { firstPageHadGap, recovery, ...asked } = state;
    const at = listAt(base);
    const next: Follows = { ...asked, due: "whole", whole: { at, topics } };
    return isAskMarked(state) ? next : queueNews(next, { listWasAsked: true });
  }
  const { base: lost, recovery, ...rest } = state;
  return { ...rest, due: "whole", whole: "wanted" };
}

function isListLost(state: Follows, { base, whole, start }: ListCall, list: SessionList): boolean {
  const own = state.base?.log_id === list.log_id ? state.base : base;
  if (own === null) return false;
  if (list.log_id === own.log_id) return list.list_seq < own.list_seq;
  return whole || (start && isAskMarked(state));
}

function takeChanged(
  before: Follows,
  state: Follows,
  call: ListCall,
  { list }: Exclude<Taken, Stored>
): Follows {
  if (isListLost(before, call, list)) {
    const { base, firstList, list: old, ...rest } = state;
    const due = state.due === "whole" ? "start" : state.due;
    return {
      ...rest,
      due: "whole",
      whole: "wanted",
      recovery: { list, ...(due === undefined ? {} : { due }) },
    };
  }
  const { due, ...adopted } = adopt(state, list, false);
  const isRecovering = call.whole || (call.start && call.base === null && isAskMarked(before));
  const news = {
    ...differences(before, list, { addsBack: isRecovering && call.base === null }),
    ...listNews(before, list),
  };
  if (due === undefined || !isRecovering)
    return queueListNews(due === undefined ? adopted : { ...adopted, due }, news);
  return afterList({ ...adopted, due: "start" }, list, news);
}

/** The sign-in on a list waits for its save exactly where that save tells of a topic that is added back. */
function afterList(
  state: Follows,
  { topics }: SessionList,
  news: Pick<SessionNews, "takenOff" | "takenOn" | "list">
): Follows {
  const next: Follows = { ...state, whole: "none" };
  const isAddedBack = news.takenOn.some(({ topic }) => !topics.includes(topic));
  return queueListNews(isAddedBack ? { ...next, recovery: "saving" } : next, news);
}

export function wholeList(state: Follows, words: readonly TopicChange[] | "not-known"): Follows {
  if (state.whole !== "wanted") {
    const next = words === "not-known" ? state : { ...state, changes: withWhole(state, words) };
    return state.listWasAsked ? next : queueNews(next, { listAskIsOver: true });
  }
  const { firstPageHadGap, recovery, ...rest } = state;
  const isKnown = words !== "not-known";
  const next: Follows = {
    ...rest,
    listWasAsked: !state.isNew,
    ...(isKnown ? { changes: withWhole(state, words) } : {}),
  };
  if (typeof recovery === "object") {
    const { list } = recovery;
    const { due: _, ...asked } = next;
    const owed = recovery.due === undefined ? asked : { ...asked, due: recovery.due };
    const news = { ...differences(next, list, { addsBack: true }), ...listNews(next, list) };
    return afterList(adopt(owed, list, false), list, news);
  }
  if (isKnown) return { ...next, whole: "ready-list" };
  return queueNews({ ...next, whole: "saving-empty" }, { followsGone: true });
}

function takeStored(
  before: Follows,
  state: Follows,
  call: ListCall,
  answer: Stored,
  now: number,
  random: () => number
): Follows {
  const { due, recovery, ...adopted } = adopt(state, answer.list, true);
  const { changes, answered, made } = settle(before, call, answer, now, random);
  return queueListNews(
    projectsBack(
      {
        ...adopted,
        under: takeOwnList(state.under, answer.list, call),
        ...(!call.signIn && due !== undefined ? { due } : {}),
        changes,
        saved: new Set([...state.saved].filter((topic) => !call.saved.includes(topic))),
        isNew: false,
        whole: "none",
        split: state.split.filter((id) => !answered.includes(id)),
      },
      now
    ),
    {
      answered,
      ...(made.length === 0 ? {} : { changes: made }),
      refused: newRefusals(before, call, answer, answered),
      ...differences(before, answer.list, { stored: { call, answer } }),
      ...listNews(before, answer.list),
      ...(answer.path_change_saved === undefined
        ? {}
        : { pathChangeSaved: answer.path_change_saved }),
    }
  );
}

function adopt(state: Follows, list: SessionList, isSignIn: boolean): Follows {
  const { log_id, list_seq, list_id } = list;
  const base = listBase(listAt(list));
  const { firstList } = state;
  const isFirst =
    firstList === undefined || firstList.log_id !== log_id
      ? isSignIn
      : list_seq < firstList.list_seq;
  return {
    ...state,
    base: { ...base, list_id },
    ...(isFirst ? { firstList: base } : {}),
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
    (refusal) => (own.has(refusal.topic) || isNewList) && !isBeingSaved(refusal)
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
    .filter(([topic, word]) => word.kind === "follow" && !now.has(topic) && !told.has(topic))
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
      !asksTo("unfollow", state.changes.get(topic)) &&
      !isAdding(topic)
  );
  const moved = new Set(stored?.answer.added);
  const toldMoves = state.news.flatMap(({ news }) =>
    news.takenOn.filter(({ reason }) => reason === "move").map(({ topic }) => topic)
  );
  for (const topic of [...state.saved, ...toldMoves]) moved.delete(topic);
  const come = [...now].filter(
    (topic) =>
      moved.has(topic) ||
      (last !== undefined &&
        !before.has(topic) &&
        !own.has(topic) &&
        !asksTo("follow", state.changes.get(topic)))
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

const asksTo = (kind: TopicChange["kind"], word: PendingChange | undefined): boolean =>
  word !== undefined && chain(word).some((one) => one.kind === kind);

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
