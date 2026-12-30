import type { SessionListLacks, SessionListResult } from "@legion/contracts/envoy-native";
import type { SessionWord, TopicChange } from "../client";
import { drawn, nowOf } from "./lanes";
import { waiting } from "./new-client";
import { newsOf, saveLater } from "./saves";
import type { Client } from "./state";
import { type Carried, OTHERS, takeIn, takenFrom } from "./topics";

const PASSIVE_AGAIN_MS = 5_000;

/** A list that is too large as a whole goes in parts. A topic that is too large alone is refused. */
export function tooLarge(client: Client, carried: Carried): void {
  const { list } = client;
  list.isCallOpen = false;
  list.adding = new Set();
  if (carried.ids.size > 1) {
    const follows = list.changes.filter(({ change }) => carried.ids.has(change.id));
    list.alone = follows
      .filter(({ change }) => change.kind === "follow")
      .map((one) => one.change.id);
    return;
  }
  list.alone = list.alone.filter((one) => !carried.ids.has(one));
  const refused = list.changes.filter(({ change }) => carried.ids.has(change.id));
  for (const one of refused) one.isSettled = true;
  const topics = refused.map(({ change }) => ({ topic: change.topic, reason: "list_too_large" }));
  const answered = refused.map(({ change }) => change.id);
  saveLater(client, {
    news: newsOf({ answered, refused: topics }),
    isHolding: false,
    whenSaved: () => {
      list.changes = list.changes.filter(({ change }) => !answered.includes(change.id));
    },
  });
}

function noteLacks(client: Client, lacks: SessionListLacks | undefined): void {
  const { list } = client;
  const since = client.confirmedAt ?? client.start.listConfirmedAt;
  const missing = [...(lacks?.projects ?? []), ...(lacks?.others ? [OTHERS] : [])];
  for (const project of missing) if (!list.losses.has(project)) list.losses.set(project, since);
}

function closeLosses(client: Client): SessionWord[] {
  const { list, rights } = client;
  const until = nowOf(client);
  return [...list.losses].flatMap(([project, since]): SessionWord[] => {
    if (project !== OTHERS && !rights.authority.projects.includes(project)) return [];
    list.losses.delete(project);
    return project === OTHERS
      ? [{ kind: "mail-may-be-missing", since, until }]
      : [{ kind: "project-back", project, since, until }];
  });
}

/** Takes in the first definite answer to a `list`, and what follows from it for the sign-in. */
export function hearResult(
  client: Client,
  result: SessionListResult,
  carried: Carried,
  passiveFor: string | undefined
): void {
  const { list, rights, flaw } = client;
  if (result.status === "ended") return;
  list.isWanted = false;
  list.above = undefined;
  if (result.status === "no_list") {
    noteLacks(client, result.lacks);
    noList(client, carried);
    return;
  }
  const { log_id: logId, list_seq: listSeq } = result.list;
  const before = list.at;
  if (before !== undefined && before.logId !== logId) list.pastLogs.add(before.logId);
  if (list.heardLog !== undefined && list.pastLogs.has(list.heardLog)) list.heardLog = undefined;
  const isHeard = list.heardLog === logId;
  if (isHeard) list.heardLog = undefined;
  list.listId = result.list.list_id;
  if (result.status === "stored") {
    for (const word of carried.words) list.words.delete(word);
    list.alone = list.alone.filter((id) => !carried.ids.has(id));
    const wasRecovering = list.recovery !== undefined || (list.hasMark && carried.isStart);
    if (carried.isStart) list.owesStart = false;
    list.owesRights = false;
    list.holdsReads = false;
    list.isNew = false;
    list.context = rights.context;
    if (list.threshold?.logId !== logId) list.threshold = { logId, seq: listSeq };
    if (passiveFor !== undefined) list.passiveStoredAt.set(passiveFor, nowOf(client));
    if (passiveFor !== undefined) list.passiveStep = 0;
    list.recovery = undefined;
    if (wasRecovering) {
      list.readsCountFrom = nowOf(client);
      client.mail.owesReadAt = nowOf(client);
    }
    takeIn(client, takenFrom(result), carried, [], closeLosses(client));
    return;
  }
  const wasOwed = list.owesStart || list.recovery !== undefined || isHeard;
  const hadRecovery = list.recovery;
  list.recovery = undefined;
  list.owesStart =
    (wasOwed && flaw !== "stops at changed") ||
    (before !== undefined && before.logId !== logId) ||
    flaw === "signs in although nothing was owed";
  if (flaw === "stops at changed") list.owesRights = false;
  list.context = result.context_id;
  list.holdsReads = false;
  if (passiveFor !== undefined) {
    list.passiveStep += 1;
    const pause = PASSIVE_AGAIN_MS * Math.min(2 ** (list.passiveStep - 1), 6);
    list.passiveNotBefore = nowOf(client) + drawn(client, pause);
  }
  noteLacks(client, result.lacks);
  const notices = result.context_id === rights.context ? closeLosses(client) : [];
  const isLower = carried.base?.logId === logId && listSeq < carried.base.listSeq;
  const isUnknown = carried.base === undefined || carried.base.logId !== logId || isLower;
  const isMarked = carried.isWhole || (carried.isStart && list.hasMark);
  const adopt = (own: readonly TopicChange[]): void => {
    const missing = own.filter(
      ({ topic, kind }) =>
        kind === "follow" &&
        !result.list.topics.includes(topic) &&
        ![...result.list.taken_off.values()].some((topics) => topics.includes(topic))
    );
    takeIn(client, takenFrom(result), carried, missing, notices);
  };
  const isAsked =
    (isLower || (isMarked && isUnknown)) &&
    (flaw !== "asks the host only after no_list" || carried.isWhole);
  if (!isAsked) adopt([]);
  else if (hadRecovery?.isFromHost) adopt(ownFollows(client, hadRecovery.topics ?? []));
  else askHost(client, (topics) => adopt(topics === "not-known" ? [] : topics));
}

function ownFollows({ list }: Client, topics: readonly string[]): TopicChange[] {
  return list.changes
    .filter(({ change }) => topics.includes(change.topic) && change.kind === "follow")
    .map(({ change }) => change);
}

function askHost(
  client: Client,
  then: (topics: readonly TopicChange[] | "not-known") => void
): void {
  const { list, outside } = client;
  list.isAsking = true;
  outside.wholeList((topics) => {
    if (client.isGone) return;
    list.isAsking = false;
    if (topics !== "not-known") {
      const known = new Set(list.changes.map(({ change }) => change.id));
      const added = topics.filter(({ id }) => !known.has(id));
      list.changes.push(...added.map((change) => waiting(change, nowOf(client))));
    }
    then(topics);
  });
}

function noList(client: Client, carried: Carried): void {
  const { list, flaw } = client;
  const isKnown = carried.base !== undefined && list.topics !== undefined;
  const recovery = {
    base: carried.base,
    topics: undefined,
    isFromHost: !isKnown,
  };
  list.recovery = recovery;
  list.heardLog = undefined;
  list.isMarkOver = false;
  list.saves = list.saves.filter(({ news }, i) => i === 0 || !news.listAskIsOver);
  const fill = (): void => {
    if (isKnown) {
      list.recovery = { ...recovery, topics: list.topics ?? [] };
      return;
    }
    askHost(client, (topics) => {
      if (topics !== "not-known") {
        const follows = topics.filter(({ kind }) => kind === "follow");
        list.recovery = { ...recovery, topics: follows.map(({ topic }) => topic) };
        return;
      }
      saveLater(client, {
        news: newsOf({ followsGone: true }),
        isHolding: true,
        whenSaved: () => {
          list.topics = [];
          list.recovery = { ...recovery, topics: [] };
        },
      });
    });
  };
  if (list.hasMark || list.isNew) {
    fill();
    return;
  }
  if (flaw === "sends it before the mark is saved") fill();
  saveLater(client, {
    news: newsOf({ listWasAsked: true }),
    isHolding: flaw !== "sends it before the mark is saved",
    whenSaved: () => {
      list.hasMark = true;
      if (list.recovery !== undefined && flaw !== "sends it before the mark is saved") fill();
    },
  });
}

/** Whether the host has yet to save a gap of the pages on which the end of the mark rests. */
export function hasOpenMarkGap({ list, mail }: Client): boolean {
  return [...list.markGaps].some((key) => !mail.gapsSaved.has(key));
}

/** Once a page was past the own gaps, and the host has saved each of these, the mark is over. */
export function endMark(client: Client): void {
  const { list, flaw } = client;
  if (!list.hasMark || !list.isMarkOver || list.recovery !== undefined) return;
  if (flaw === "never ends the mark") return;
  if (hasOpenMarkGap(client) && flaw !== "ends the mark with the first gap") return;
  if (list.saves.some(({ news }) => news.listAskIsOver)) return;
  saveLater(client, {
    news: newsOf({ listAskIsOver: true }),
    isHolding: false,
    whenSaved: () => {
      if (list.isMarkOver) list.hasMark = false;
    },
  });
}
