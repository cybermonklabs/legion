import {
  AGENT_TOPIC_PREFIX,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  topicForms,
  uncapturedTopicWarning,
} from "@legion/contracts";
import type { SessionTopicGap } from "@legion/contracts/envoy-native";
import type { LedgerState } from "../delivery-ledger";
import type { ListAt, SessionGap, TakenOff, TopicChange } from "../native/session-news";
import { taskSubagentOwner } from "../task-subagent-address";
import { isOwnSubject } from "./follows";
import type { FollowPayload, HostRecordPayloads, RecordView } from "./records";
import {
  missingSince,
  type NativeList,
  type NativeSession,
  type NativeSessionPayload,
  type Notice,
} from "./records-native";
import {
  type AskedAt,
  asksAlone,
  type FollowLine,
  followChange,
  linesByAsk,
  type SavedFollows,
  savedFollows,
  unansweredAskOf,
} from "./saved-follows";
import type { SessionMailOptions, SessionNews, SessionWord } from "./session-mail";
import {
  addedBackWords,
  FOLLOWS_GONE,
  keptBackWords,
  leavesOutWords,
  leftOutWords,
  movedWords,
  RECORD_LOST,
  refusedWords,
  replacedWords,
  sessionWords,
  takenOnWords,
} from "./session-mail-words";

export type NativeStep =
  | { readonly kind: "follow-change"; readonly payload: HostRecordPayloads["follow-change"] }
  | { readonly kind: "native-session"; readonly payload: NativeSessionPayload };

interface NewsWriter {
  readonly newId: () => string;
  readonly gapText: string | undefined;
  readonly isRecordNew: boolean;
  readonly hasNoPast: boolean;
}

const listGapNotice = (gapId: string, at?: ListAt): string =>
  ["list-gap", gapId, at?.listSeq, at?.write].join(":");

const oldPathNotice = (session: string): string => `old-path:${session}`;

export const lossNotice = (at: number): string => `record-lost:${at}`;

export const recordLost = (recordLostAt: number) => ({
  recordLostAt,
  notices: [{ id: lossNotice(recordLostAt), text: RECORD_LOST }],
});

export const hasHandledMail = ({ completions }: RecordView): boolean =>
  completions.some(({ logStoredAt }) => logStoredAt !== undefined);

export const showsLostRecord = (
  view: RecordView,
  gap: Pick<SessionGap, "kind" | "session">,
  knewList: boolean | undefined = view.native.knewList
): boolean =>
  knewList === true &&
  gap.kind === "lost" &&
  gap.session === view.binding.sessionId &&
  view.native.recordLostAt === undefined &&
  !hasHandledMail(view);

const LIST_LOST_NOTICE = "list-lost";
const owesListLost = ({ native }: RecordView): boolean =>
  native.knewList === true && native.list === undefined && !native.noticeIds.has(LIST_LOST_NOTICE);

const missingMailNotice = (recordLostAt: number): string => `mail-may-be-missing:${recordLostAt}`;

const lostProjectsLine = (recordLostAt: number): string =>
  `${missingMailNotice(recordLostAt)}:host`;

export function lostProjectsNotice(
  { noticeIds }: NativeSession,
  recordLostAt: number
): readonly Notice[] {
  const id = lostProjectsLine(recordLostAt);
  if (noticeIds.has(id) || noticeIds.has(missingMailNotice(recordLostAt))) return [];
  return [{ id, text: sessionWords({ kind: "mail-may-be-missing" }, false) }];
}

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
  sessionId: string,
  { state: saved, asked }: SavedFollows,
  next: ReadonlySet<string>
): FollowPayload | undefined {
  const unfollowed = new Set(saved?.unfollowed);
  for (const topic of saved?.topics ?? [])
    if (!next.has(topic) && !isOwnSubject(sessionId, topic))
      unfollowed.add(normalizeSubscriptionTopic(topic));
  for (const topic of next) unfollowed.delete(normalizeSubscriptionTopic(topic));
  const state: LedgerState = { ...saved, topics: [...next], unfollowed: [...unfollowed] };
  if (saved !== undefined) return followChange(saved, state);
  const names = asked.filter((topic) => next.has(topic));
  return { operation: "replace", ...state, ...(names.length === 0 ? {} : { asked: names }) };
}

function changeOfNames(
  view: RecordView,
  asked: readonly string[],
  askedBefore: readonly string[]
): FollowPayload | undefined {
  const saved = savedFollows(view);
  const isKept = (topic: string) => !askedBefore.includes(topic);
  const names = [...new Set([...saved.asked.filter(isKept), ...asked])];
  const topics = new Set(saved.state?.topics ?? unlistedWishes(view).follow);
  return followChange(
    { topics: [], asked: [...saved.asked] },
    { topics: [], asked: names.filter((topic) => topics.has(topic)) }
  );
}

function step(native: NativeSessionPayload, follows: FollowPayload | undefined): NativeStep {
  return follows === undefined
    ? { kind: "native-session", payload: native }
    : { kind: "follow-change", payload: { ...follows, native } };
}

const NOT_STORED = "not_stored";
const gapOfTopic = (sessionId: string, gap: SessionTopicGap): string =>
  gap.what.includes(NOT_STORED)
    ? uncapturedTopicWarning(gap.topic, sessionId)
    : leavesOutWords(gap);

const saysTheSame = (left: SessionTopicGap, right: SessionTopicGap): boolean =>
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
      const { noticeIds, recordLostAt } = native;
      if (recordLostAt === undefined) return { id: newId(), text };
      const toldByHost = lostProjectsLine(recordLostAt);
      if (noticeIds.has(toldByHost)) return { id: toldByHost, text };
      const onLoss = missingMailNotice(recordLostAt);
      return { id: hasProjectRecord && !noticeIds.has(onLoss) ? onLoss : newId(), text };
    }
    default:
      return { id: newId(), text };
  }
}

function noticesOf(
  view: RecordView,
  saved: LedgerState | undefined,
  next: ReadonlySet<string> | undefined,
  staysFollowed: (topic: string) => boolean,
  news: SessionNews,
  { newId, gapText }: NewsWriter
): readonly Notice[] {
  const { native } = view;
  const notices: Notice[] = [];
  const add = (text: string, id = newId()): void => {
    notices.push({ id, text });
  };
  if (news.gap !== undefined && gapText !== undefined) {
    const { gap_id: gapId } = news.gap;
    notices.push({ id: listGapNotice(gapId, news.list?.at), text: gapText, gapId });
  }
  if (news.followsGone === true)
    add(FOLLOWS_GONE, owesListLost(view) ? LIST_LOST_NOTICE : undefined);
  const move = JSON.stringify(news.pathChangeSaved ?? native.pathChangeSaved ?? "");
  const aboutTopic = (topic: string): string => `not-followed:${JSON.stringify(topic)}:${move}:`;
  const answered = new Map(
    [...native.changes.values()]
      .filter(({ id }) => news.answered.includes(id))
      .map(({ id, topic }) => [topic, id])
  );
  for (const refusal of news.refused) {
    const { topic } = refusal;
    if (staysFollowed(topic)) continue;
    const about = aboutTopic(topic);
    const change = answered.get(topic);
    const wasFollowed = saved?.topics.includes(topic);
    if (change !== undefined) {
      if (wasFollowed !== false) add(refusedWords(refusal), about + change);
    } else if (wasFollowed === true) add(refusedWords(refusal), about + newId());
    else if (![...native.noticeIds].some((id) => id.startsWith(about)))
      add(refusedWords(refusal), about);
  }
  const newest = newestChanges(view);
  for (const removal of news.takenOff) {
    const { topic, reason } = removal;
    const isOwnEnd =
      newest.get(topic)?.kind === "unfollow" &&
      !topicForms(normalizeSubscriptionTopic(topic)).some(
        (form) => saved?.topics.includes(form) && !staysFollowed(form)
      );
    if (!isOwnEnd && (reason === "changed_elsewhere" || !staysFollowed(topic)))
      add(refusedWords(removal), aboutTopic(topic) + newId());
  }
  for (const left of news.list?.leavesOut ?? [])
    if (native.list?.leavesOut?.some((known) => saysTheSame(known, left)) !== true)
      add(gapOfTopic(view.binding.sessionId, left));
  const takenOn = news.takenOn.filter(({ topic }) => next?.has(topic) === true);
  const known = new Set(saved?.topics);
  for (const topic of native.list?.at.untold ?? []) known.delete(topic);
  const moved = takenOn
    .filter(({ topic, reason }) => reason === "move" && !known.has(topic))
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
  const { recordLostAt } = native;
  if (news.projectRecord !== undefined && recordLostAt !== undefined) {
    const onLoss = missingMailNotice(recordLostAt);
    if (!notices.some(({ id }) => id === onLoss))
      notices.push(...lostProjectsNotice(native, recordLostAt));
  }
  return notices;
}

export function savedListOf({
  at: { listSeq, cameBy, ...at },
  topics,
}: NativeList): NonNullable<SessionMailOptions["savedList"]> {
  return {
    topics,
    at: {
      ...at,
      listSeq: BigInt(listSeq),
      ...(cameBy === undefined ? {} : { cameBy: BigInt(cameBy) }),
    },
  };
}

function recordOf({
  at: { listSeq, cameBy, ...at },
  topics,
  leavesOut,
}: NonNullable<SessionNews["list"]>): NativeList {
  return {
    topics,
    leavesOut,
    at: {
      ...at,
      listSeq: String(listSeq),
      ...(cameBy === undefined ? {} : { cameBy: String(cameBy) }),
    },
  };
}

function listWithout(
  list: NativeList | undefined,
  isGone: (topic: string) => boolean
): NativeList | undefined {
  if (list?.topics.some(isGone) !== true) return undefined;
  return {
    ...list,
    topics: list.topics.filter((topic) => !isGone(topic)),
    leavesOut: list.leavesOut?.filter(({ topic }) => !isGone(topic)),
  };
}

export type ListedTopics = Pick<NativeList, "topics">;

const closedBy = ({ takenOff }: SessionNews): ReadonlySet<string> =>
  new Set(takenOff.flatMap(({ topic, reason }) => (reason === "changed_elsewhere" ? [] : [topic])));

export function listOfLibraryAfter(
  before: ListedTopics | undefined,
  news: SessionNews
): ListedTopics | undefined {
  const topics = (news.list ?? before)?.topics;
  const closed = closedBy(news);
  return (
    topics && {
      topics: news.followsGone === true ? [] : topics.filter((topic) => !closed.has(topic)),
    }
  );
}

export function stepOfNews(
  view: RecordView,
  heard: SessionNews,
  ofLibrary: ListedTopics | undefined,
  writer: NewsWriter
): {
  readonly step: NativeStep | undefined;
  readonly asks: readonly TopicChange[];
  readonly isStillWanted: ((now: RecordView) => boolean) | undefined;
} {
  const { native } = view;
  const { sessionId } = view.binding;
  const savedBefore = savedFollows(view);
  const saved = savedBefore.state;
  const isFollowed = normalized(saved?.topics ?? []);
  const listsNow = heard.list === undefined ? [ofLibrary, native.list] : [heard.list];
  const mayBeListed = listsNow.map((list) => list && normalized(list.topics));
  const isAskOver = (topic: string): boolean => {
    const ask = unansweredAskOf(savedBefore, topic);
    return (
      ask !== undefined &&
      heard.answered.includes(ask.id) &&
      mayBeListed.every((topics) => topics?.has(normalizeSubscriptionTopic(topic)) === false)
    );
  };
  const newest = newestChanges(view);
  const isAskedAgain = (topic: string): boolean =>
    !isAskOver(topic) &&
    (savedBefore.leftSinceListed.has(topic) || newest.get(topic)?.kind === "unfollow") &&
    topicForms(normalizeSubscriptionTopic(topic)).some((form) => isFollowed.has(form));
  const news: SessionNews = {
    ...heard,
    takenOff: heard.takenOff.filter(
      ({ topic, reason }) => reason !== "changed_elsewhere" || !isAskedAgain(topic)
    ),
  };
  const { list } = news;
  const closed = closedBy(news);
  const listed = new Set(list?.topics);
  const isNamedIn = (ends: ReadonlySet<string>, topic: string): boolean =>
    ends.has(topic) ||
    (!listed.has(topic) &&
      topicForms(normalizeSubscriptionTopic(topic)).some((form) => ends.has(form)));
  const answered = new Set(news.answered);
  for (const { id, topic, wasFollowed } of native.changes.values())
    if (wasFollowed === true && isNamedIn(closed, topic)) answered.add(id);
  const byLibrary = news.changes ?? [];
  const { leftSinceAsked } = savedBefore;
  const isLeft = (topic: string): boolean => isLeftSinceAsked(view, savedBefore, topic);
  const open = [...native.changes.values()];
  const standing = open.filter(({ topic, kind }) => {
    const isAsked = newest.get(topic)?.kind === "follow";
    const isSaved = isFollowed.has(normalizeSubscriptionTopic(topic));
    return kind === "follow" ? !isLeft(topic) && (isAsked || !isSaved) : !isAsked && !isSaved;
  });
  const unanswered = [...byLibrary, ...standing].filter(({ id }) => !answered.has(id));
  const takenOff = new Set(news.takenOff.map(({ topic }) => topic));
  const ended = new Set([...news.refused.map(({ topic }) => topic), ...takenOff]);
  const isEnded = (topic: string) => ended.has(topic) || isNamedIn(takenOff, topic);
  for (const { topic } of unanswered) {
    ended.delete(topic);
    takenOff.delete(topic);
  }
  const waiting = new Map(unanswered.map((change) => [change.topic, change]));
  const openFollows = normalized(
    open.flatMap(({ topic, kind }) => (kind === "follow" ? [topic] : []))
  );
  const isAskLeft = (topic: string): boolean => {
    const ask = leftSinceAsked.get(normalizeSubscriptionTopic(topic));
    return (
      (ask !== undefined && heard.answered.includes(ask)) ||
      topicForms(normalizeSubscriptionTopic(topic)).some((form) => openFollows.has(form))
    );
  };
  const leaves = (list?.topics ?? [])
    .filter((topic) => isLeft(topic) && isAskLeft(topic) && waiting.get(topic)?.kind !== "unfollow")
    .map((topic): TopicChange => ({ id: writer.newId(), topic, kind: "unfollow" }));
  const lackedNow = lackedByEnvoy(view, list);
  const endsUnsaid: TakenOff[] = [];
  for (const topic of lackedNow) {
    if (!isAskOver(topic) || waiting.has(topic) || isEnded(topic)) continue;
    takenOff.add(topic);
    endsUnsaid.push({ topic, reason: "changed_elsewhere" });
  }
  const base =
    list === undefined
      ? news.followsGone === true
        ? []
        : saved?.topics
      : [...list.topics, ...notAtEnvoy(view, view.native.list ?? list)];
  const next =
    base === undefined
      ? undefined
      : followed(
          base.filter((topic) => !isEnded(topic)),
          [...unanswered, ...leaves]
        );
  const staysFollowed = (topic: string): boolean =>
    next === undefined ? waiting.get(topic)?.kind === "follow" : next.has(topic);
  const ends = { ...news, takenOff: [...news.takenOff, ...endsUnsaid] };
  const notices = noticesOf(view, saved, next, staysFollowed, ends, writer);
  const told = new Set(news.takenOn.map(({ topic }) => topic));
  const changes = unanswered
    .filter(({ topic, wasFollowed }) => wasFollowed === true && told.has(topic))
    .map(({ wasFollowed: _, ...change }) => change);
  const lacked =
    list === undefined
      ? []
      : lackedNow.filter(
          (topic) => next?.has(topic) === true && !topic.startsWith(ROLE_TOPIC_PREFIX)
        );
  const openAsk = (topic: string): TopicChange | undefined =>
    waiting.get(topic) ?? openAskOf(view, savedBefore, topic);
  const newAsks = lacked
    .filter((topic) => openAsk(topic) === undefined)
    .map(
      (topic): TopicChange => ({ id: writer.newId(), topic, kind: "follow", wasFollowed: true })
    );
  const openAsks = lacked.flatMap((topic) => openAsk(topic) ?? []);
  const made = [...newAsks, ...leaves];
  const isGone = (topic: string): boolean => news.followsGone === true || closed.has(topic);
  const given = list && recordOf(list);
  const listToSave = listWithout(given ?? native.list, isGone) ?? given;
  const { knewList } = news;
  const isWordKept = knewList === true ? writer.isRecordNew : writer.hasNoPast;
  const payload: NativeSessionPayload = {
    ...(byLibrary.length === 0 ? {} : { libraryChanges: byLibrary }),
    ...(changes.length + made.length === 0 ? {} : { changes: [...changes, ...made] }),
    ...(answered.size === 0 ? {} : { answered: [...answered] }),
    ...(listToSave === undefined ? {} : { list: listToSave }),
    ...(news.pathChangeSaved === undefined ? {} : { pathChangeSaved: news.pathChangeSaved }),
    ...(news.listWasAsked === true ? { wholeList: "asked" as const } : {}),
    ...(news.listAskIsOver === true || news.gap?.followsSlept === true
      ? { wholeList: "over" as const }
      : {}),
    ...(news.replaced === undefined ? {} : { replaced: news.replaced }),
    ...(news.projectRecord === undefined ? {} : { projectRecord: news.projectRecord }),
    ...(news.gap === undefined || writer.gapText !== undefined ? {} : { gaps: [news.gap.gap_id] }),
    ...(knewList === undefined || !isWordKept ? {} : { knewList }),
    ...(notices.length === 0 ? {} : { notices }),
  };
  const follows = next === undefined ? undefined : followStep(sessionId, savedBefore, next);
  const isNothing = follows === undefined && Object.keys(payload).length === 0;
  const isStillWanted = (now: RecordView): boolean => {
    const savedNow = savedFollows(now);
    return (
      newAsks.every(({ topic }) => savedNow.state?.topics.includes(topic) === true) &&
      leaves.every(({ topic }) => isLeftSinceAsked(now, savedNow, topic))
    );
  };
  return {
    step: isNothing ? undefined : step(payload, follows),
    asks: [...openAsks, ...made],
    isStillWanted: made.length === 0 ? undefined : isStillWanted,
  };
}

function stepOfWishes(
  view: RecordView,
  wanted: readonly Pick<TopicChange, "topic" | "kind">[],
  newId: () => string
): { readonly step: NativeStep; readonly changes: readonly TopicChange[] } {
  const savedBefore = savedFollows(view);
  const saved = savedBefore.state;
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
      saved === undefined
        ? undefined
        : followStep(view.binding.sessionId, savedBefore, followed(saved.topics, changes))
    ),
    changes,
  };
}

export interface OwnAsks {
  readonly names: readonly string[];
  readonly askedAt: AskedAt;
}

export type NativeLine = NativeStep & { readonly at?: number | undefined };

const lineOf = ({ change, askedAt }: FollowLine): NativeLine => ({
  kind: "follow-change",
  payload: change,
  at: askedAt,
});

export function linesOfWishes(
  view: RecordView,
  wanted: readonly Pick<TopicChange, "topic" | "kind">[],
  newId: () => string,
  { names, askedAt }: OwnAsks
): { readonly lines: readonly NativeLine[]; readonly changes: readonly TopicChange[] } {
  const { step, changes } = stepOfWishes(view, wanted, newId);
  const wished = changes.flatMap(({ topic, kind }) => (kind === "follow" ? [topic] : []));
  const asked = names.filter((name) => wished.includes(name));
  if (step.kind === "native-session" || step.payload.operation === "replace")
    return { lines: [step, ...asksAlone(wished, asked, askedAt).map(lineOf)], changes };
  const { payload } = step;
  const change = { ...payload, added: { ...payload.added, asked } };
  return { lines: linesByAsk(change, askedAt).map(lineOf), changes };
}

export function linesOfNames(
  view: RecordView,
  { names, askedAt }: OwnAsks,
  askedBefore: readonly string[]
): readonly NativeLine[] {
  const change = changeOfNames(view, names, askedBefore);
  return change === undefined ? [] : linesByAsk(change, askedAt).map(lineOf);
}

export function splitByAsk<Wish extends Pick<TopicChange, "topic" | "kind">>(
  view: RecordView,
  wanted: readonly Wish[]
): { readonly open: readonly TopicChange[]; readonly unasked: readonly Wish[] } {
  const saved = savedFollows(view);
  const open: TopicChange[] = [];
  const unasked = wanted.filter(({ topic, kind }) => {
    const isSaved = kind === "follow" && saved.state?.topics.includes(topic) === true;
    const ask = isSaved ? openAskOf(view, saved, topic) : undefined;
    if (ask !== undefined) open.push(ask);
    return ask === undefined;
  });
  return { open, unasked };
}

function openAskOf(
  { native }: RecordView,
  saved: SavedFollows,
  topic: string
): TopicChange | undefined {
  const ask = unansweredAskOf(saved, topic);
  return ask && (native.changes.get(ask.id) ?? { ...ask, kind: "follow", wasFollowed: true });
}

const isLeftSinceAsked = (
  { binding }: RecordView,
  { leftSinceAsked }: SavedFollows,
  topic: string
): boolean =>
  leftSinceAsked.has(normalizeSubscriptionTopic(topic)) && !isOwnSubject(binding.sessionId, topic);

const normalized = (topics: Iterable<string>): ReadonlySet<string> =>
  new Set([...topics].map(normalizeSubscriptionTopic));

export function notAtEnvoy(view: RecordView, list?: Pick<NativeList, "topics">): readonly string[] {
  const asked = normalized(followed([], newestChanges(view).values()));
  return lackedByEnvoy(view, list).filter((topic) => !asked.has(normalizeSubscriptionTopic(topic)));
}

export function lackedByEnvoy(
  view: RecordView,
  list: Pick<NativeList, "topics"> | undefined = view.native.list
): readonly string[] {
  if (list === undefined) return [];
  const { sessionId } = view.binding;
  const { state, leftSinceListed } = savedFollows(view);
  const listed = list.topics.filter((topic) => !leftSinceListed.has(topic));
  const ends = [...newestChanges(view).values()].filter(({ kind }) => kind === "unfollow");
  const known = normalized(followed(listed, ends));
  return (state?.topics ?? []).filter(
    (topic) =>
      !known.has(normalizeSubscriptionTopic(topic)) &&
      !isOwnSubject(sessionId, topic) &&
      !isOwnSubagent(sessionId, topic)
  );
}

export function answeredByListener(
  { native }: RecordView,
  topics: Iterable<string>
): NativeSessionPayload | undefined {
  const settled = normalized(topics);
  const answered = [...native.changes.values()].flatMap(({ id, topic }) =>
    settled.has(normalizeSubscriptionTopic(topic)) ? [id] : []
  );
  return answered.length === 0 ? undefined : { answered };
}

export function unlistedWishes(
  view: RecordView
): Readonly<Record<TopicChange["kind"], readonly string[]>> {
  const wishes: Record<TopicChange["kind"], string[]> = { follow: [], unfollow: [] };
  if (savedFollows(view).state !== undefined) return wishes;
  for (const { topic, kind } of newestChanges(view).values()) wishes[kind].push(topic);
  return wishes;
}

export function wishesOnRelay(
  topics: readonly string[],
  isKeptBack: (topic: string) => boolean,
  warnings: readonly string[] = []
): { readonly keptBack: readonly string[]; readonly lines: readonly string[] } {
  const keptBack = topics.filter(isKeptBack);
  const about = warnings.filter((warning) =>
    topics.some((topic) => warning.startsWith(`${topic} `) || warning.startsWith(`${topic}: `))
  );
  return { keptBack, lines: [...keptBack.map(keptBackWords), ...about] };
}

export function changedOnRelay(
  view: RecordView,
  newId: () => string
): NativeSessionPayload | undefined {
  const savedBefore = savedFollows(view);
  if (savedBefore.state === undefined) return undefined;
  const isFollowed = normalized(savedBefore.state.topics);
  const wanted = [...newestChanges(view).values()].flatMap(({ topic, kind }) => {
    const isSaved = isFollowed.has(normalizeSubscriptionTopic(topic));
    if (!isSaved && !isLeftSinceAsked(view, savedBefore, topic)) return [];
    const now = isSaved ? "follow" : "unfollow";
    return kind === now ? [] : [{ topic, kind: now } as const];
  });
  if (wanted.length === 0) return undefined;
  const overtaken = new Set(wanted.map(({ topic }) => topic));
  const answered = [...view.native.changes.values()].flatMap(({ id, topic }) =>
    overtaken.has(topic) ? [id] : []
  );
  return { changes: stepOfWishes(view, wanted, newId).changes, answered };
}

export function wholeListStep(
  view: RecordView,
  newId: () => string
): {
  readonly step: NativeStep | undefined;
  readonly answer: readonly TopicChange[] | "not-known";
} {
  const { sessionId } = view.binding;
  const neverHadOne = view.native.knewList === false;
  const topics = savedFollows(view).state?.topics ?? (neverHadOne ? [] : undefined);
  if (topics === undefined || owesListLost(view)) return { step: undefined, answer: "not-known" };
  const newest = newestChanges(view);
  const answer = topicOrder(sessionId, topics).map((topic): TopicChange => {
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
    answer,
  };
}
