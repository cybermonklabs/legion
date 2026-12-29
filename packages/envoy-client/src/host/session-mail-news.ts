import { normalizeSubscriptionTopic } from "@legion/contracts";
import type { LedgerState } from "../delivery-ledger";
import { isOwnSubject } from "./follows";
import {
  type FollowPayload,
  type HostRecordPayloads,
  type LeftOut,
  missingSince,
  type NativeSessionPayload,
  type Notice,
  type RecordView,
  type TopicChange,
} from "./records";
import { followChange, savedFollows } from "./saved-follows";
import type { SessionNews, SessionWord, TopicRefusal } from "./session-mail-types";
import {
  addedWords,
  FOLLOWS_GONE,
  leavesOutWords,
  leftOutWords,
  refusedWords,
  replacedWords,
  sessionWords,
} from "./session-mail-words";

export type NativeStep =
  | { readonly kind: "follow-change"; readonly payload: HostRecordPayloads["follow-change"] }
  | { readonly kind: "native-session"; readonly payload: NativeSessionPayload };

export const oldPathNotice = (session: string): string => `old-path:${session}`;

export const missingMailNotice = (recordLostAt: number): string =>
  `mail-may-be-missing:${recordLostAt}`;

export function topicOrder(sessionId: string, topics: Iterable<string>): readonly string[] {
  const all = [...new Set(topics)].sort();
  return [
    ...all.filter((topic) => isOwnSubject(sessionId, topic)),
    ...all.filter((topic) => !isOwnSubject(sessionId, topic)),
  ];
}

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
  newId: () => string
): Notice {
  const text = sessionWords(word);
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
    case "mail-may-be-missing":
      return {
        id: native.recordLostAt === undefined ? newId() : missingMailNotice(native.recordLostAt),
        text,
      };
    default:
      return { id: newId(), text };
  }
}

function noticesOf(
  view: RecordView,
  saved: LedgerState | undefined,
  news: SessionNews,
  newId: () => string
): readonly Notice[] {
  const { native } = view;
  const notices: Notice[] = [];
  const add = (text: string, id = newId()): void => {
    notices.push({ id, text });
  };
  const ended = ({ topic }: TopicRefusal): boolean =>
    saved === undefined || saved.topics.includes(topic);
  if (news.followsGone === true) add(FOLLOWS_GONE);
  for (const refusal of news.refused.filter(ended)) add(refusedWords(refusal));
  for (const refusal of news.takenOff.filter(ended)) add(refusedWords(refusal));
  for (const left of news.list?.leavesOut ?? [])
    if (native.list?.leavesOut?.some((known) => saysTheSame(known, left)) !== true)
      add(leavesOutWords(left));
  if (
    saved !== undefined &&
    news.list !== undefined &&
    news.pathChangeSaved !== undefined &&
    news.pathChangeSaved !== native.pathChangeSaved
  ) {
    const known = new Set([...saved.topics, ...[...native.changes.values()].map((c) => c.topic)]);
    const added = news.list.topics.filter((topic) => !known.has(topic));
    if (added.length > 0) add(addedWords(added));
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
  for (const word of news.notices ?? []) notices.push(wordNotice(view, word, newId));
  return notices;
}

export function stepOfNews(
  view: RecordView,
  news: SessionNews,
  firstConnectedAt: number,
  newId: () => string
): NativeStep | undefined {
  const { native } = view;
  const saved = savedFollows(view).state;
  const { list } = news;
  const answered = new Set(news.answered);
  const unanswered = [...native.changes.values()].filter(({ id }) => !answered.has(id));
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
  const notices = noticesOf(view, saved, news, newId);
  const payload: NativeSessionPayload = {
    ...(news.answered.length === 0 ? {} : { answered: news.answered }),
    ...(list === undefined
      ? {}
      : {
          list: {
            topics: list.topics,
            leavesOut: list.leavesOut,
            at: { logId: list.at.logId, listSeq: String(list.at.listSeq) },
          },
          ...(native.connectedAt === undefined ? { connectedAt: firstConnectedAt } : {}),
        }),
    ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
    ...(news.listAskIsOver === true ? { wholeList: "over" as const } : {}),
    ...(news.replaced === undefined ? {} : { replaced: news.replaced }),
    ...(news.projectRecord === undefined ? {} : { projectRecord: news.projectRecord }),
    ...(notices.length === 0 ? {} : { notices }),
  };
  const follows = next === undefined ? undefined : followStep(saved, next);
  return follows === undefined && Object.keys(payload).length === 0
    ? undefined
    : step(payload, follows);
}

export function stepOfWishes(view: RecordView, changes: readonly TopicChange[]): NativeStep {
  const saved = savedFollows(view).state;
  return step(
    { changes },
    saved === undefined ? undefined : followStep(saved, followed(saved.topics, changes))
  );
}

export function wholeListStep(
  view: RecordView,
  newId: () => string
): { readonly step: NativeStep; readonly answer: readonly TopicChange[] | "not-known" } {
  const saved = savedFollows(view).state;
  const newest = new Map([...view.native.changes.values()].map((change) => [change.topic, change]));
  const answer = topicOrder(view.binding.sessionId, saved?.topics ?? []).map((topic) => {
    const waiting = newest.get(topic);
    return waiting?.kind === "follow" ? waiting : { id: newId(), topic, kind: "follow" as const };
  });
  const changes = answer.filter(({ id }) => !view.native.changes.has(id));
  return {
    step: {
      kind: "native-session",
      payload: { wholeList: "asked", ...(changes.length === 0 ? {} : { changes }) },
    },
    answer: saved === undefined ? "not-known" : answer,
  };
}
