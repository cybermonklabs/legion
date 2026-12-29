import { normalizeSubscriptionTopic } from "@legion/contracts";
import type { LedgerState } from "../delivery-ledger";
import type { LeftOut, SessionNews, SessionWord, TopicChange } from "../native/host";
import { isOwnSubject } from "./follows";
import type { FollowPayload, HostRecordPayloads, RecordView } from "./records";
import { missingSince, type NativeSessionPayload, type Notice } from "./records-native";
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
  hasProjectRecord: boolean,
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
    case "mail-may-be-missing": {
      const { since, until } = word;
      if (until !== undefined) return { id: `mail-may-be-missing:${since}:${until}`, text };
      const { recordLostAt } = native;
      const onLoss = recordLostAt === undefined ? undefined : missingMailNotice(recordLostAt);
      // The first record of projects after a loss brings the line on that loss.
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
  /** Without saved follows, only the saved notices tell a repeat from a new refusal. */
  const tellRefusal = (refusal: SessionNews["refused"][number]): void => {
    const about = `not-followed:${JSON.stringify(refusal.topic)}:`;
    const change = [...native.changes.values()].findLast(
      ({ id, topic }) => topic === refusal.topic && news.answered.includes(id)
    );
    if (saved !== undefined) add(refusedWords(refusal));
    else if (change !== undefined || ![...native.noticeIds].some((id) => id.startsWith(about)))
      add(refusedWords(refusal), `${about}${change?.id ?? ""}`);
  };
  for (const refusal of [...news.refused, ...news.takenOff])
    if (saved?.topics.includes(refusal.topic) !== false && next?.has(refusal.topic) !== true)
      tellRefusal(refusal);
  for (const left of news.list?.leavesOut ?? [])
    if (native.list?.leavesOut?.some((known) => saysTheSame(known, left)) !== true)
      add(leavesOutWords(left));
  const takenOn = news.takenOn.filter(({ topic }) => next?.has(topic) === true);
  // The service names a move's topics until the host has saved them. The library compares before it
  // names the others, and it adds back a topic of the saved list that Envoy's list had lost.
  const moved = takenOn
    .filter(({ topic, reason }) => reason === "move" && saved?.topics.includes(topic) !== true)
    .map(({ topic }) => topic);
  if (moved.length > 0) add(movedWords(moved));
  for (const { topic, reason } of takenOn) {
    if (reason === "move") continue;
    const isAddedBack = native.list?.topics.includes(topic) === true;
    add(isAddedBack ? addedBackWords(topic) : takenOnWords(topic));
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
  const payload: NativeSessionPayload = {
    ...(made.length === 0 ? {} : { libraryChanges: made }),
    ...(news.answered.length === 0 ? {} : { answered: news.answered }),
    ...(list === undefined
      ? {}
      : {
          list: {
            topics: list.topics,
            leavesOut: list.leavesOut,
            at: { ...list.at, listSeq: String(list.at.listSeq) },
          },
          ...(native.connectedAt === undefined ? { connectedAt: firstConnectedAt } : {}),
        }),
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
