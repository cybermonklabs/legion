import type {
  HeartbeatMail,
  SessionList,
  SessionListBase,
  SessionListChange,
  SessionListResult,
  SessionTopicGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import { pause } from "./wait";

export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
}

export interface TakenOff {
  readonly topic: string;
  readonly reason: string;
}

export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
}

export interface SessionNews {
  readonly answered: readonly string[];
  readonly changes?: readonly TopicChange[];
  readonly list?: {
    readonly topics: readonly string[];
    readonly leavesOut: readonly SessionTopicGap[];
    readonly at: ListAt;
  };
  readonly refused: readonly SessionTopicRefusal[];
  readonly takenOff: readonly TakenOff[];
  readonly takenOn: readonly {
    readonly topic: string;
    readonly reason: "move" | "changed_elsewhere";
  }[];
  readonly followsGone?: true;
  readonly pathChangeSaved?: string;
  readonly listAskIsOver?: true;
}

export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly savedList?: { readonly at: ListAt; readonly topics: readonly string[] };
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: boolean;
  readonly isNew: boolean;
}

export interface PendingChange extends TopicChange {
  readonly until?: number;
  readonly before: readonly { readonly id: string; readonly kind: TopicChange["kind"] }[];
}

export interface ListCall extends Omit<SessionListChange, "request_id"> {
  readonly call: number;
  readonly version: number;
  readonly signIn: boolean;
  readonly topics: readonly string[];
  readonly changes: readonly PendingChange[];
}

interface NewsEntry {
  readonly id: number;
  readonly news: SessionNews;
}

export interface Follows {
  readonly base?: SessionListBase & { readonly list_id?: string };
  readonly firstList?: SessionListBase;
  readonly due?: "start" | "whole" | "rights";
  readonly changes: ReadonlyMap<string, PendingChange>;
  readonly saved: ReadonlySet<string>;
  readonly isNew: boolean;
  readonly version: number;
  readonly calls: number;
  readonly open?: ListCall;
  readonly listAnswers: number;
  readonly answeredCall: number;
  readonly otherList?: { readonly list_seq: bigint; readonly after: number };
  readonly news: readonly NewsEntry[];
  readonly newsCount: number;
  readonly list?: SessionList;
  readonly savedList?: SessionMailOptions["savedList"];
  readonly pathChangeSaved?: string;
  readonly whole:
    | "none"
    | "wanted"
    | "saving-empty"
    | "ready-empty"
    | "ready-list"
    | { readonly at: ListAt; readonly topics: readonly string[] };
  readonly listWasAsked: boolean;
  readonly firstPageHadGap?: boolean;
  readonly split: readonly string[];
  readonly endIsOut: boolean;
}

export function newFollows(options: SessionMailOptions): Follows {
  return change(
    {
      due: "start",
      ...(options.savedList === undefined
        ? {}
        : { base: { log_id: options.savedList.at.logId, list_seq: options.savedList.at.listSeq } }),
      ...(options.savedList === undefined ? {} : { savedList: options.savedList }),
      ...(options.pathChangeSaved === undefined
        ? {}
        : { pathChangeSaved: options.pathChangeSaved }),
      changes: new Map(),
      saved: new Set(),
      isNew: options.isNew,
      version: 0,
      calls: 0,
      listAnswers: 0,
      answeredCall: 0,
      news: [],
      newsCount: 0,
      whole: "none",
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
    if (previous?.id === word.id || previous?.before.some((older) => older.id === word.id))
      continue;
    changes.delete(word.topic);
    changes.set(word.topic, {
      ...word,
      before:
        previous === undefined
          ? []
          : [...previous.before, { id: previous.id, kind: previous.kind }],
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
  const restoring = typeof state.whole === "object" ? state.whole : undefined;
  if (
    state.due === "whole" &&
    restoring === undefined &&
    state.whole !== "ready-empty" &&
    state.whole !== "ready-list"
  )
    return undefined;
  let changes: readonly PendingChange[] = [];
  if (state.due === "whole") {
    changes =
      state.whole === "ready-empty" || restoring !== undefined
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
    if (changes.length === 0 && state.saved.size === 0 && state.otherList === undefined)
      return undefined;
  }
  return {
    call: state.calls + 1,
    version: state.version,
    signIn: state.due !== undefined,
    start: state.due === "start" || state.due === "whole",
    whole: state.due === "whole",
    base:
      restoring !== undefined
        ? { log_id: restoring.at.logId, list_seq: restoring.at.listSeq }
        : state.due === "whole" || state.base === undefined
          ? null
          : { log_id: state.base.log_id, list_seq: state.base.list_seq },
    topics: restoring?.topics ?? state.list?.topics ?? state.savedList?.topics ?? [],
    new_session: state.isNew,
    ...((state.due === "start" || state.due === "whole") && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved }
      : {}),
    add:
      restoring?.topics ??
      changes.filter((word) => word.kind === "follow").map((word) => word.topic),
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
  answer: SessionListResult | "list_too_large",
  now: number,
  random: () => number
): Follows {
  if (answer !== "list_too_large" && answer.status === "ended") return state;
  if (state.endIsOut || call.version !== state.version || call.call <= state.answeredCall)
    return state;
  const { open, otherList, ...rest } = state;
  let next: Follows = {
    ...rest,
    ...(open !== undefined && open.call > call.call ? { open } : {}),
    ...(otherList !== undefined && (answer === "list_too_large" || call.call <= otherList.after)
      ? { otherList }
      : {}),
    answeredCall: call.call,
    listAnswers: state.listAnswers + 1,
  };
  if (answer !== "list_too_large" && answer.status === "no_list") {
    if (call.base !== null) {
      return {
        ...next,
        due: "whole",
        whole: {
          at: { logId: call.base.log_id, listSeq: call.base.list_seq },
          topics: call.topics,
        },
      };
    }
    const { base, ...withoutBase } = next;
    return { ...withoutBase, due: "whole", whole: "wanted" };
  }
  if (answer === "list_too_large") {
    if (call.changes.length === 1 && call.changes[0]?.kind === "follow") {
      const word = call.changes[0];
      const current = state.changes.get(word.topic);
      if (
        (current?.id !== word.id && !current?.before.some((older) => older.id === word.id)) ||
        state.news.some((entry) => entry.news.answered.includes(word.id))
      )
        return next;
      return queueNews(next, {
        answered: [...word.before.map((older) => older.id), word.id],
        refused: [{ topic: word.topic, reason: "list_too_large" }],
        takenOff: [],
        takenOn: [],
      });
    }
    return {
      ...next,
      split: [...new Set([...next.split, ...call.changes.map((word) => word.id)])],
    };
  }
  const { list } = answer;
  let firstList = state.firstList;
  const restored = call.whole && call.base !== null;
  if (restored && answer.status === "changed" && list.log_id !== call.base?.log_id) {
    const { base, firstList, list, ...withoutList } = next;
    return { ...withoutList, due: "whole", whole: "wanted" };
  }
  if (
    (answer.status === "stored" || restored) &&
    (firstList === undefined || firstList.log_id !== list.log_id)
  ) {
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
    : {
        list: {
          topics: list.topics,
          leavesOut: list.leaves_out,
          at: { logId: list.log_id, listSeq: list.list_seq },
        },
      };
  const takenOff = [...unseenTakenOff(next, topicRemovals(list.taken_off))];
  const takenOn: SessionNews["takenOn"][number][] = [];
  const before =
    [...state.news].reverse().find((entry) => entry.news.list !== undefined)?.news.list?.topics ??
    state.savedList?.topics ??
    [];
  const own = answer.status === "stored" ? call.changes : [];
  for (const topic of before) {
    const pending = state.changes.get(topic);
    if (
      !list.topics.includes(topic) &&
      !takenOff.some((word) => word.topic === topic) &&
      !(
        answer.status === "stored" &&
        (answer.refused.some((word) => word.topic === topic) ||
          answer.later?.topics.includes(topic))
      ) &&
      !state.saved.has(topic) &&
      !call.saved.includes(topic) &&
      !state.news.some((entry) => entry.news.takenOff.some((word) => word.topic === topic)) &&
      pending?.kind !== "unfollow" &&
      !pending?.before.some((older) => older.kind === "unfollow") &&
      !own.some((word) => word.topic === topic)
    ) {
      takenOff.push({ topic, reason: "changed_elsewhere" });
    }
  }
  const added = answer.status === "stored" ? (answer.added ?? []) : [];
  for (const topic of list.topics) {
    const pending = state.changes.get(topic);
    if (
      added.includes(topic) &&
      !state.saved.has(topic) &&
      !state.news.some((entry) =>
        entry.news.takenOn.some((word) => word.topic === topic && word.reason === "move")
      )
    ) {
      takenOn.push({ topic, reason: "move" });
    } else if (
      !before.includes(topic) &&
      pending?.kind !== "follow" &&
      !pending?.before.some((older) => older.kind === "follow") &&
      !own.some((word) => word.topic === topic)
    ) {
      takenOn.push({ topic, reason: "changed_elsewhere" });
    }
  }
  if (answer.status === "changed") {
    if (restored) {
      const { due, ...adopted } = next;
      return queueNews(
        { ...adopted, whole: "none" },
        { answered: [], refused: [], takenOff, takenOn, ...listNews }
      );
    }
    return queueNews(
      { ...next, ...(call.whole ? { due: "start" as const, whole: "none" as const } : {}) },
      { answered: [], refused: [], takenOff, takenOn, ...listNews }
    );
  }
  const { due, ...withoutDue } = next;
  const saved = new Set(next.saved);
  for (const topic of call.saved) saved.delete(topic);
  const changes = new Map(next.changes);
  const answered: string[] = [];
  const made: TopicChange[] = [];
  if (restored && answer.later !== undefined) {
    const until = pause(answer.later.retry_after_ms, now, random).until;
    for (const topic of answer.later.topics) {
      const word: TopicChange = { id: `${list.list_id}/${topic}`, topic, kind: "follow" };
      if (changes.has(topic)) continue;
      made.push(word);
      changes.set(topic, { ...word, until, before: [] });
    }
  }
  for (const word of call.changes) {
    if (answer.later?.topics.includes(word.topic)) {
      const current = changes.get(word.topic);
      if (current?.id === word.id)
        changes.set(word.topic, {
          ...current,
          until: pause(answer.later.retry_after_ms, now, random).until,
        });
    } else {
      const current = state.changes.get(word.topic);
      for (const id of [...word.before.map((older) => older.id), word.id]) {
        if (
          (current?.id === id || current?.before.some((older) => older.id === id)) &&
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
      whole: "none",
      split: next.split.filter((id) => !answered.includes(id)),
    },
    {
      answered,
      ...(made.length === 0 ? {} : { changes: made }),
      refused: answer.refused.filter(
        (refusal) =>
          (call.changes.some(
            (word) => word.topic === refusal.topic && answered.includes(word.id)
          ) ||
            (restored && !sameList(state.list, list))) &&
          !state.news.some((entry) =>
            entry.news.refused.some(
              (word) =>
                word.topic === refusal.topic &&
                word.reason === refusal.reason &&
                word.instead === refusal.instead
            )
          )
      ),
      takenOff,
      takenOn,
      ...listNews,
      ...(answer.path_change_saved === undefined
        ? {}
        : { pathChangeSaved: answer.path_change_saved }),
    }
  );
}

export function wholeList(state: Follows, words: readonly TopicChange[] | "not-known"): Follows {
  if (state.whole !== "wanted") return state;
  const { firstPageHadGap, ...beforePage } = state;
  const next = {
    ...beforePage,
    listWasAsked: !state.isNew,
  };
  if (words === "not-known")
    return queueNews(
      { ...next, whole: "saving-empty" },
      { answered: [], refused: [], takenOff: [], takenOn: [], followsGone: true }
    );
  const changes = new Map<string, PendingChange>();
  for (const word of words) {
    const previous = changes.get(word.topic);
    changes.delete(word.topic);
    changes.set(word.topic, {
      ...word,
      before:
        previous === undefined
          ? []
          : [...previous.before, { id: previous.id, kind: previous.kind }],
    });
  }
  for (const [topic, word] of state.changes) {
    const fromWhole = changes.get(topic);
    changes.set(
      topic,
      fromWhole !== undefined && fromWhole.id !== word.id
        ? state.news.some((entry) => entry.news.answered.includes(word.id))
          ? {
              ...fromWhole,
              before: [...word.before, { id: word.id, kind: word.kind }, ...fromWhole.before],
            }
          : {
              ...word,
              before: [
                ...fromWhole.before,
                { id: fromWhole.id, kind: fromWhole.kind },
                ...word.before,
              ],
            }
        : word
    );
  }
  return { ...next, changes, whole: "ready-list" };
}

export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const ended = new Set(entry.news.answered);
  const changes = new Map<string, PendingChange>();
  for (const [topic, word] of state.changes) {
    if (!ended.has(word.id))
      changes.set(topic, { ...word, before: word.before.filter((older) => !ended.has(older.id)) });
  }
  const saved = new Set(state.saved);
  for (const word of entry.news.takenOff)
    if (word.reason !== "changed_elsewhere") saved.add(word.topic);
  for (const word of entry.news.takenOn) if (word.reason === "move") saved.add(word.topic);
  return {
    ...state,
    changes,
    saved,
    ...(entry.news.list === undefined
      ? {}
      : { savedList: { at: entry.news.list.at, topics: entry.news.list.topics } }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news: state.news.slice(1),
    ...(entry.news.followsGone ? { whole: "ready-empty" as const } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  };
}

export function heartbeat(
  state: Follows,
  listAnswers: number,
  word: Extract<HeartbeatMail, { readonly state: "known" }>
): Follows {
  if (state.endIsOut || listAnswers !== state.listAnswers) return state;
  let next = state;
  if (state.base !== undefined && state.base.log_id !== word.log_id) next = signIn(state, "log");
  else if ((word.list_seq === null || word.replaces_wanted) && state.due === undefined)
    next = signIn(state, "start");
  else if (
    state.due !== "whole" &&
    state.base !== undefined &&
    word.list_seq !== null &&
    word.list_seq !== state.base.list_seq &&
    state.otherList === undefined
  )
    next = { ...state, otherList: { list_seq: word.list_seq, after: state.calls } };
  return queueNews(next, {
    answered: [],
    refused: [],
    takenOff: unseenTakenOff(next, topicRemovals(word.taken_off)),
    takenOn: [],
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
        state: queueNews(judged, {
          answered: [],
          refused: [],
          takenOff: [],
          takenOn: [],
          listAskIsOver: true,
        }),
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
    news.takenOn.length === 0 &&
    news.list === undefined &&
    (news.changes?.length ?? 0) === 0 &&
    news.pathChangeSaved === undefined &&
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

function sameList(a: SessionList | undefined, b: SessionList): boolean {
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

function topicRemovals(words: ReadonlyMap<string, readonly string[]>): readonly TakenOff[] {
  const removed: TakenOff[] = [];
  for (const [reason, topics] of words) for (const topic of topics) removed.push({ topic, reason });
  return removed;
}
