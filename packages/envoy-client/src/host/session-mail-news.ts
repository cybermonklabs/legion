import { AGENT_TOPIC_PREFIX, normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import type { LedgerState } from "../delivery-ledger";
import type { LeftOut, SessionNews, SessionWord, TopicChange } from "../native/host";
import { taskSubagentOwner } from "../task-subagent-address";
import { isOwnSubject } from "./follows";
import type { FollowPayload, HostRecordPayloads, RecordView } from "./records";
import {
  missingSince,
  type NativeSession,
  type NativeSessionPayload,
  type Notice,
} from "./records-native";
import { followChange, savedFollows } from "./saved-follows";
import {
  addedBackWords,
  FOLLOWS_GONE,
  leavesOutWords,
  leftOutWords,
  movedWords,
  refusedWords,
  replacedWords,
  sessionWords,
  takenOnWords,
} from "./session-mail-words";

export type NativeStep =
  | { readonly kind: "follow-change"; readonly payload: HostRecordPayloads["follow-change"] }
  | { readonly kind: "native-session"; readonly payload: NativeSessionPayload };

export const oldPathNotice = (session: string): string => `old-path:${session}`;

export const missingMailNotice = (recordLostAt: number): string =>
  `mail-may-be-missing:${recordLostAt}`;

const mayBeginEarlier = (
  { connectedAt, connectedAtUnsure, recordLostAt }: NativeSession,
  since: number | undefined
): boolean =>
  since !== undefined &&
  (since === recordLostAt || (connectedAtUnsure === true && since === connectedAt));

export function topicOrder(sessionId: string, topics: Iterable<string>): readonly string[] {
  const all = [...new Set(topics)].sort();
  return [
    ...all.filter((topic) => isOwnSubject(sessionId, topic)),
    ...all.filter((topic) => !isOwnSubject(sessionId, topic)),
  ];
}

const isOwnSubagent = (sessionId: string, topic: string): boolean =>
  topicForms(topic).some(
    (form) =>
      form.startsWith(AGENT_TOPIC_PREFIX) &&
      taskSubagentOwner(form.slice(AGENT_TOPIC_PREFIX.length)) === sessionId
  );

const newestChanges = ({ native }: RecordView): Map<string, TopicChange> =>
  new Map([...native.changes.values()].map((change) => [change.topic, change]));

function followed(topics: Iterable<string>, changes: Iterable<TopicChange>): ReadonlySet<string> {
  const next = new Set(topics);
  for (const { topic, kind } of changes) {
    if (kind === "follow") next.add(topic);
    else next.delete(topic);
  }
  return next;
}

function followStep(
  saved: LedgerState | undefined,
  next: ReadonlySet<string>
): FollowPayload | undefined {
  const unfollowed = new Set(saved?.unfollowed);
  for (const topic of saved?.topics ?? [])
    if (!next.has(topic)) unfollowed.add(normalizeSubscriptionTopic(topic));
  for (const topic of next) unfollowed.delete(normalizeSubscriptionTopic(topic));
  const state: LedgerState = { ...saved, topics: [...next], unfollowed: [...unfollowed] };
  return saved === undefined ? { operation: "replace", ...state } : followChange(saved, state);
}

function step(native: NativeSessionPayload, follows: FollowPayload | undefined): NativeStep {
  return follows === undefined
    ? { kind: "native-session", payload: native }
    : { kind: "follow-change", payload: { ...follows, native } };
}

const saysTheSame = (left: LeftOut, right: LeftOut): boolean =>
  left.topic === right.topic &&
  left.what.length === right.what.length &&
  left.what.every((word) => right.what.includes(word));

function wordNotice(
  { native }: RecordView,
  word: SessionWord,
  hasProjectRecord: boolean,
  newId: () => string
): Notice {
  const text = sessionWords(word, mayBeginEarlier(native, word.since));
  switch (word.kind) {
    case "project-lost":
      return { id: `project-lost:${word.project}:${word.since}`, text };
    case "project-back": {
      const about = `project-back:${word.project}:`;
      const replaces = [...native.notices.keys()].find(
        (id) => id.startsWith(about) && Number(id.slice(about.length).split(":")[0]) > word.since
      );
      return {
        id: `${about}${word.since}:${word.until}`,
        text,
        ...(replaces === undefined ? {} : { replaces }),
      };
    }
    case "mail-may-be-missing": {
      const { since, until } = word;
      if (until !== undefined) return { id: `mail-may-be-missing:${since}:${until}`, text };
      const { recordLostAt } = native;
      const onLoss = recordLostAt === undefined ? undefined : missingMailNotice(recordLostAt);
      if (onLoss !== undefined && hasProjectRecord && !native.noticeIds.has(onLoss))
        return { id: onLoss, text };
      return { id: newId(), text };
    }
    default:
      return { id: newId(), text };
  }
}

function noticesOf(
  view: RecordView,
  saved: LedgerState | undefined,
  next: ReadonlySet<string> | undefined,
  news: SessionNews,
  newId: () => string
): readonly Notice[] {
  const { native } = view;
  const notices: Notice[] = [];
  const add = (text: string, id = newId()): void => {
    notices.push({ id, text });
  };
  if (news.followsGone === true) add(FOLLOWS_GONE);
  const tellRefusal = (refusal: SessionNews["refused"][number]): void => {
    const about = `not-followed:${JSON.stringify(refusal.topic)}:`;
    const change = [...native.changes.values()]
      .reverse()
      .find(({ id, topic }) => topic === refusal.topic && news.answered.includes(id));
    if (saved !== undefined) add(refusedWords(refusal));
    else if (change !== undefined || ![...native.noticeIds].some((id) => id.startsWith(about)))
      add(refusedWords(refusal), `${about}${change?.id ?? ""}`);
  };
  const staysFollowed = (topic: string): boolean => next?.has(topic) === true;
  for (const refusal of news.refused)
    if (saved?.topics.includes(refusal.topic) !== false && !staysFollowed(refusal.topic))
      tellRefusal(refusal);
  const newest = newestChanges(view);
  for (const removal of news.takenOff) {
    const { topic, reason } = removal;
    const isOwnEnd = newest.get(topic)?.kind === "unfollow";
    if (saved?.topics.includes(topic) !== false && !isOwnEnd && (reason === "changed_elsewhere" || !staysFollowed(topic)))
      tellRefusal(removal);
  }
  for (const left of news.list?.leavesOut ?? [])
    if (native.list?.leavesOut?.some((known) => saysTheSame(known, left)) !== true)
      add(leavesOutWords(left));
  const takenOn = news.takenOn.filter(({ topic }) => next?.has(topic) === true);
  const moved = takenOn
    .filter(({ topic, reason }) => reason === "move" && saved?.topics.includes(topic) !== true)
    .map(({ topic }) => topic);
  if (moved.length > 0) add(movedWords(moved));
  const followedBefore = new Set(native.list?.topics);
  for (const { topic, wasFollowed } of native.changes.values())
    if (wasFollowed === true) followedBefore.add(topic);
  for (const { topic, reason } of takenOn) {
    if (reason === "move") continue;
    add(followedBefore.has(topic) ? addedBackWords(topic) : takenOnWords(topic));
  }
  for (const answer of news.replaced ?? []) {
    const replaced = native.replaced.find(({ session }) => session === answer.session);
    if (replaced?.answer?.answer === answer.answer && replaced.answer.by === answer.by) continue;
    const text = replacedWords(
      answer,
      replaced === undefined ? "not-known" : missingSince(replaced)
    );
    if (text === undefined) continue;
    if (answer.answer === "went-back") add(text, oldPathNotice(answer.session));
    else add(text);
  }
  if (news.leftOut !== undefined)
    add(leftOutWords(news.leftOut), `left-out:${news.leftOut.count}:${news.leftOut.since}`);
  for (const word of news.notices ?? [])
    notices.push(wordNotice(view, word, news.projectRecord !== undefined, newId));
  return notices;
}

function listWithout(
  list: NativeSession["list"],
  isGone: (topic: string) => boolean
): NativeSession["list"] {
  if (list?.topics.some(isGone) !== true) return undefined;
  return {
    ...list,
    topics: list.topics.filter((topic) => !isGone(topic)),
    leavesOut: list.leavesOut?.filter(({ topic }) => !isGone(topic)),
  };
}

export function stepOfNews(
  view: RecordView,
  news: SessionNews,
  newId: () => string
): NativeStep | undefined {
  const { native } = view;
  const saved = savedFollows(view).state;
  const { list } = news;
  const closed = new Set(
    news.takenOff.flatMap(({ topic, reason }) => (reason === "changed_elsewhere" ? [] : [topic]))
  );
  const answered = new Set(news.answered);
  for (const { id, topic, wasFollowed } of native.changes.values())
    if (wasFollowed === true && closed.has(topic)) answered.add(id);
  const made = news.changes ?? [];
  const unanswered = [...made, ...native.changes.values()].filter(({ id }) => !answered.has(id));
  const ended = new Set([...news.refused, ...news.takenOff].map(({ topic }) => topic));
  for (const { topic } of unanswered) ended.delete(topic);
  const base = list?.topics ?? (news.followsGone === true ? [] : saved?.topics);
  const next =
    base === undefined
      ? undefined
      : followed(
          base.filter((topic) => !ended.has(topic)),
          unanswered
        );
  const notices = noticesOf(view, saved, next, news, newId);
  const told = new Set(news.takenOn.map(({ topic }) => topic));
  const changes = unanswered
    .filter(({ topic, wasFollowed }) => wasFollowed === true && told.has(topic))
    .map(({ wasFollowed: _, ...change }) => change);
  const listToSave =
    list === undefined
      ? listWithout(native.list, (topic) => news.followsGone === true || closed.has(topic))
      : {
          topics: list.topics,
          leavesOut: list.leavesOut,
          at: { ...list.at, listSeq: String(list.at.listSeq) },
        };
  const payload: NativeSessionPayload = {
    ...(made.length === 0 ? {} : { libraryChanges: made }),
    ...(changes.length === 0 ? {} : { changes }),
    ...(answered.size === 0 ? {} : { answered: [...answered] }),
    ...(listToSave === undefined ? {} : { list: listToSave }),
    ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
    ...(news.listAskIsOver === true ? { wholeList: "over" as const } : {}),
    ...(news.listWasAsked === true ? { wholeList: "asked" as const } : {}),
    ...(news.replaced === undefined ? {} : { replaced: news.replaced }),
    ...(news.projectRecord === undefined ? {} : { projectRecord: news.projectRecord }),
    ...(notices.length === 0 ? {} : { notices }),
  };
  const follows = next === undefined ? undefined : followStep(saved, next);
  return follows === undefined && Object.keys(payload).length === 0
    ? undefined
    : step(payload, follows);
}

export function stepOfWishes(
  view: RecordView,
  wanted: readonly Pick<TopicChange, "topic" | "kind">[],
  newId: () => string
): { readonly step: NativeStep; readonly changes: readonly TopicChange[] } {
  const saved = savedFollows(view).state;
  const newest = newestChanges(view);
  const changes = wanted.map(({ topic, kind }) => {
    const waiting = newest.get(topic);
    const wasFollowed =
      waiting === undefined
        ? saved?.topics.includes(topic) === true && !isOwnSubagent(view.binding.sessionId, topic)
        : waiting.wasFollowed === true;
    const change: TopicChange = {
      id: newId(),
      topic,
      kind,
      ...(kind === "follow" && wasFollowed ? { wasFollowed: true as const } : {}),
    };
    newest.set(topic, change);
    return change;
  });
  return {
    step: step(
      { changes },
      saved === undefined ? undefined : followStep(saved, followed(saved.topics, changes))
    ),
    changes,
  };
}

export function wholeListStep(
  view: RecordView,
  newId: () => string
): {
  readonly step: NativeStep | undefined;
  readonly answer: readonly TopicChange[] | "not-known";
} {
  const { sessionId } = view.binding;
  const saved = savedFollows(view).state;
  const newest = newestChanges(view);
  const answer = topicOrder(sessionId, saved?.topics ?? []).map((topic): TopicChange => {
    const waiting = newest.get(topic);
    if (waiting?.kind === "follow") return waiting;
    return {
      id: newId(),
      topic,
      kind: "follow",
      ...(isOwnSubagent(sessionId, topic) ? {} : { wasFollowed: true as const }),
    };
  });
  const changes = answer.filter(({ id }) => !view.native.changes.has(id));
  return {
    step: changes.length === 0 ? undefined : { kind: "native-session", payload: { changes } },
    answer: saved === undefined ? "not-known" : answer,
  };
}
