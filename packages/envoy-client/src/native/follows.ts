export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
}

export interface LeftOut {
  readonly topic: string;
  readonly what: readonly string[];
}

export interface TopicRefusal {
  readonly topic: string;
  readonly reason: string;
  readonly instead?: string;
}

export interface TakenOff {
  readonly topic: string;
  readonly reason: string;
}

export interface StoredList {
  readonly log_id: string;
  readonly list_seq: bigint;
  readonly list_id: string;
  readonly topics: readonly string[];
  readonly leaves_out: readonly LeftOut[];
  readonly taken_off: readonly TakenOff[];
}

export interface SessionNews {
  readonly answered: readonly string[];
  readonly list?: { readonly topics: readonly string[]; readonly leavesOut: readonly LeftOut[] };
  readonly refused: readonly TopicRefusal[];
  readonly takenOff: readonly TakenOff[];
  readonly later?: readonly TopicChange[];
  readonly followsGone?: true;
  readonly listAskIsOver?: true;
}

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly string[];
}

export interface ListCall {
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly start: boolean;
  readonly whole: boolean;
  readonly base: { readonly log_id: string; readonly list_seq: bigint } | null;
  readonly new_session: boolean;
  readonly add: readonly string[];
  readonly remove: readonly string[];
  readonly saved: readonly string[];
  readonly changes: readonly PendingChange[];
}

export type ListAnswer =
  | {
      readonly status: "stored";
      readonly list: StoredList;
      readonly refused: readonly TopicRefusal[];
      readonly later?: { readonly topics: readonly string[]; readonly until: number };
    }
  | { readonly status: "changed"; readonly list: StoredList }
  | { readonly status: "no_list" }
  | { readonly status: "list_too_large" };

interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
}

export interface Follows {
  readonly base?: { readonly log_id: string; readonly list_seq: bigint; readonly list_id: string };
  readonly firstList?: { readonly log_id: string; readonly list_seq: bigint };
  readonly due?: "start" | "whole" | "rights";
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly saved: ReadonlySet<string>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  readonly listAnswers: number;
  readonly answeredCall: number;
  readonly news: readonly NewsEntry[];
  readonly newsCount: number;
  readonly list?: StoredList;
  readonly wholeRequested: boolean;
  readonly wholeReady: boolean;
  readonly wholeUnknown: boolean;
  readonly listWasAsked: boolean;
  readonly firstPageHadGap?: boolean;
  readonly split: readonly string[];
  readonly endIsOut: boolean;
}

export function newFollows(options: {
  readonly changes: readonly TopicChange[];
  readonly isNew: boolean;
  readonly listWasAsked?: boolean;
}): Follows {
  return change(
    {
      due: "start",
      changes: new Map(),
      saved: new Set(),
      isNew: options.isNew,
      version: 0,
      calls: 0,
      listAnswers: 0,
      answeredCall: 0,
      news: [],
      newsCount: 0,
      wholeRequested: false,
      wholeReady: false,
      wholeUnknown: false,
      listWasAsked: options.listWasAsked ?? false,
      split: [],
      endIsOut: false,
    },
    options.changes
  );
}

export function change(state: Follows, words: readonly TopicChange[]): Follows {
  const changes = new Map(state.changes);
  for (const word of words) {
    const previous = changes.get(word.topic);
    if (previous?.id === word.id || previous?.before.includes(word.id)) continue;
    changes.delete(word.topic);
    changes.set(word.topic, {
      ...word,
      before: previous === undefined ? [] : [...previous.before, previous.id],
    });
  }
  return { ...state, changes };
}

export function reconnect(state: Follows): Follows {
  const { open, ...rest } = state;
  return { ...rest, version: state.version + 1 };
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
    due: why === "log" ? "start" : (state.due ?? (why === "rights" ? "rights" : "start")),
  };
}

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (state.endIsOut || state.open !== undefined) return undefined;
  if (state.due === "whole" && !state.wholeReady) return undefined;
  let changes: readonly PendingChange[] = [];
  if (state.due === "whole") {
    changes = state.wholeUnknown
      ? []
      : [...state.changes.values()].filter((word) => word.kind === "follow");
  } else if (state.due === undefined) {
    changes = [...state.changes.values()].filter(
      (word) =>
        (word.until === undefined || now >= word.until) &&
        !state.news.some((entry) => entry.news.answered.includes(word.id))
    );
    const splitting = changes.filter((word) => state.split.includes(word.id));
    if (splitting.length > 0) {
      const ends = splitting.filter((word) => word.kind === "unfollow");
      changes = ends.length > 0 ? ends : splitting.slice(0, 1);
    }
    if (changes.length === 0 && state.saved.size === 0) return undefined;
  }
  return {
    call: state.calls + 1,
    version: state.version,
    signIn: state.due !== undefined,
    start: state.due === "start" || state.due === "whole",
    whole: state.due === "whole",
    base:
      state.due === "whole" || state.base === undefined
        ? null
        : { log_id: state.base.log_id, list_seq: state.base.list_seq },
    new_session: state.isNew,
    add: changes.filter((word) => word.kind === "follow").map((word) => word.topic),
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
    : { state: { ...state, calls: call.call, open: call }, call };
}

export function takeAnswer(
  state: Follows,
  call: ListCall,
  answer: ListAnswer,
  _now: number
): Follows {
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  const { open, ...rest } = state;
  let next: Follows = {
    ...rest,
    ...(open !== undefined && open.call > call.call ? { open } : {}),
    answeredCall: call.call,
    listAnswers: state.listAnswers + 1,
  };
  if (answer.status === "no_list") {
    const { base, ...withoutBase } = next;
    return { ...withoutBase, due: "whole", wholeRequested: true, wholeReady: false };
  }
  if (answer.status === "list_too_large") {
    if (call.changes.length === 1 && call.changes[0]?.kind === "follow") {
      const word = call.changes[0];
      const current = state.changes.get(word.topic);
      if (
        (current?.id !== word.id && !current?.before.includes(word.id)) ||
        state.news.some((entry) => entry.news.answered.includes(word.id))
      )
        return next;
      return queueNews(next, {
        answered: [...word.before, word.id],
        refused: [{ topic: word.topic, reason: "list_too_large" }],
        takenOff: [],
      });
    }
    return {
      ...next,
      split: [...new Set([...next.split, ...call.changes.map((word) => word.id)])],
    };
  }
  const { list } = answer;
  let firstList = state.firstList;
  if (answer.status === "stored" && (firstList === undefined || firstList.log_id !== list.log_id)) {
    firstList = { log_id: list.log_id, list_seq: list.list_seq };
  } else if (
    firstList !== undefined &&
    firstList.log_id === list.log_id &&
    list.list_seq < firstList.list_seq
  ) {
    firstList = { log_id: list.log_id, list_seq: list.list_seq };
  }
  next = {
    ...next,
    base: { log_id: list.log_id, list_seq: list.list_seq, list_id: list.list_id },
    ...(firstList === undefined ? {} : { firstList }),
    list,
  };
  const listNews = sameList(state.list, list)
    ? {}
    : { list: { topics: list.topics, leavesOut: list.leaves_out } };
  const takenOff = unseenTakenOff(next, list.taken_off);
  if (answer.status === "changed") {
    return queueNews(
      { ...next, ...(call.whole ? { due: "start" as const, wholeReady: false } : {}) },
      { answered: [], refused: [], takenOff, ...listNews }
    );
  }
  const { due, ...withoutDue } = next;
  const saved = new Set(next.saved);
  for (const topic of call.saved) saved.delete(topic);
  const changes = new Map(next.changes);
  const answered: string[] = [];
  const later: TopicChange[] = [];
  for (const word of call.changes) {
    if (answer.later?.topics.includes(word.topic)) {
      later.push({ id: word.id, topic: word.topic, kind: word.kind });
      const current = changes.get(word.topic);
      if (current?.id === word.id)
        changes.set(word.topic, { ...current, until: answer.later.until });
    } else {
      const current = state.changes.get(word.topic);
      for (const id of [...word.before, word.id]) {
        if (
          (current?.id === id || current?.before.includes(id)) &&
          !state.news.some((entry) => entry.news.answered.includes(id))
        )
          answered.push(id);
      }
    }
  }
  return queueNews(
    {
      ...withoutDue,
      ...(!call.signIn && due !== undefined ? { due } : {}),
      changes,
      saved,
      isNew: false,
      wholeReady: false,
      wholeUnknown: false,
      wholeRequested: false,
      split: next.split.filter((id) => !answered.includes(id)),
    },
    {
      answered,
      refused: answer.refused.filter((refusal) =>
        call.changes.some((word) => word.topic === refusal.topic && answered.includes(word.id))
      ),
      takenOff,
      ...listNews,
      ...(later.length === 0 ? {} : { later }),
    }
  );
}

export function wholeList(state: Follows, words: readonly TopicChange[] | "not-known"): Follows {
  if (!state.wholeRequested) return state;
  const { firstPageHadGap, ...beforePage } = state;
  const next = {
    ...beforePage,
    wholeRequested: false,
    wholeUnknown: false,
    listWasAsked: !state.isNew,
  };
  if (words === "not-known")
    return queueNews(
      { ...next, wholeUnknown: true },
      { answered: [], refused: [], takenOff: [], followsGone: true }
    );
  const changes = new Map<string, PendingChange>();
  for (const word of words) {
    const previous = changes.get(word.topic);
    changes.delete(word.topic);
    changes.set(word.topic, {
      ...word,
      before: previous === undefined ? [] : [...previous.before, previous.id],
    });
  }
  for (const [topic, word] of state.changes) {
    const fromWhole = changes.get(topic);
    changes.set(
      topic,
      fromWhole !== undefined && fromWhole.id !== word.id
        ? state.news.some((entry) => entry.news.answered.includes(word.id))
          ? { ...fromWhole, before: [...word.before, word.id, ...fromWhole.before] }
          : { ...word, before: [...fromWhole.before, fromWhole.id, ...word.before] }
        : word
    );
  }
  return { ...next, changes, wholeReady: true };
}

export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const ended = new Set(entry.news.answered);
  const changes = new Map<string, PendingChange>();
  for (const [topic, word] of state.changes) {
    if (!ended.has(word.id))
      changes.set(topic, { ...word, before: word.before.filter((older) => !ended.has(older)) });
  }
  const saved = new Set(state.saved);
  for (const word of entry.news.takenOff) saved.add(word.topic);
  return {
    ...state,
    changes,
    saved,
    news: state.news.slice(1),
    ...(entry.news.followsGone ? { wholeReady: true } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  };
}

export function heartbeat(
  state: Follows,
  listAnswers: number,
  word: {
    readonly log_id: string;
    readonly list_seq: bigint | null;
    readonly taken_off: readonly TakenOff[];
    readonly replaces_wanted?: boolean;
  }
): Follows {
  if (state.endIsOut || listAnswers !== state.listAnswers) return state;
  let next = state;
  if (state.base !== undefined && state.base.log_id !== word.log_id) next = signIn(state, "log");
  else if ((word.list_seq === null || word.replaces_wanted) && state.due === undefined)
    next = signIn(state, "start");
  else if (state.base !== undefined && word.list_seq !== null) {
    next = { ...state, base: { ...state.base, list_seq: word.list_seq } };
    if (
      state.firstList !== undefined &&
      state.firstList.log_id === word.log_id &&
      word.list_seq < state.firstList.list_seq
    ) {
      next = { ...next, firstList: { log_id: word.log_id, list_seq: word.list_seq } };
    }
  }
  return queueNews(next, {
    answered: [],
    refused: [],
    takenOff: unseenTakenOff(next, word.taken_off),
  });
}

export function gapSaved(state: Follows): Follows {
  return { ...state, listWasAsked: false };
}

export function firstPage(
  state: Follows,
  hasGap: boolean
): { readonly state: Follows; readonly followsSlept: boolean } {
  if (!state.listWasAsked || state.firstPageHadGap !== undefined)
    return { state, followsSlept: false };
  const judged = { ...state, firstPageHadGap: hasGap };
  return hasGap
    ? { state: judged, followsSlept: true }
    : {
        state: queueNews(judged, { answered: [], refused: [], takenOff: [], listAskIsOver: true }),
        followsSlept: false,
      };
}

export function endSent(state: Follows): Follows {
  return { ...reconnect(state), endIsOut: true };
}

function queueNews(state: Follows, news: SessionNews): Follows {
  if (
    news.answered.length === 0 &&
    news.refused.length === 0 &&
    news.takenOff.length === 0 &&
    news.list === undefined &&
    news.later === undefined &&
    !news.followsGone &&
    !news.listAskIsOver
  )
    return state;
  const id = state.newsCount + 1;
  return { ...state, newsCount: id, news: [...state.news, { id, news }] };
}

function unseenTakenOff(state: Follows, words: readonly TakenOff[]): readonly TakenOff[] {
  return words.filter(
    (word) =>
      !state.saved.has(word.topic) &&
      !state.news.some((entry) =>
        entry.news.takenOff.some((pending) => pending.topic === word.topic)
      )
  );
}

function sameList(a: StoredList | undefined, b: StoredList): boolean {
  return (
    a !== undefined &&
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
