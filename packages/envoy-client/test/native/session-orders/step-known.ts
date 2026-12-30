import type { Session } from "../../../src/native/session";
import type { World } from "./world";

type Entry = Session["row"]["entries"][number];
type Pace = Session["lanes"]["list"];
export function attemptOf(attempt: Session["attempts"][number], state: Session): unknown {
  const { follows, mailbox } = state;
  switch (attempt.kind) {
    case "list": {
      const { call, version, changes, debts, savedNews, ...list } = attempt.list;
      return {
        ...list,
        changes: changes.map(({ id, before, wasFollowed }) => [id, before, wasFollowed]),
        relations: [
          version === follows.version,
          call > follows.answeredCall,
          call > (follows.otherList?.after ?? 0),
          call === follows.open?.call,
          toldSince(follows, savedNews),
        ],
        debts: {
          start: debts.start !== undefined && debts.start === follows.debts.start,
          rights: debts.rights !== undefined && debts.rights === follows.debts.rights,
        },
      };
    }
    case "mail": {
      const { version, ...read } = attempt.read;
      return {
        kind: "mail",
        ...read,
        holds: version === mailbox.version,
        isAfterGaps: attempt.call > (state.gapDemand ?? Number.POSITIVE_INFINITY),
      };
    }
    default: {
      const { call, ...rest } = attempt;
      return rest;
    }
  }
}

/** @internal The removals whose notice was not saved when a call went out that saw this many saves: its answer ends none of them. */
export function toldSince({ told }: Session["follows"], savedNews: number): readonly string[] {
  return [...told].flatMap(([topic, { notice }]) => (savedNews < notice ? [topic] : []));
}

function paceOf({ wait, blockedAt, isRepair }: Pace, now: number): unknown {
  return {
    isRepair,
    wait: wait && {
      isOpen: wait.call !== undefined,
      since: wait.since,
      missingSince: wait.missingSince,
      tries: wait.tries,
      until: Math.max(wait.until, now),
    },
    blockedAt,
  };
}

function entryOf({ key, item, place, since, refused, failed }: Entry): unknown {
  return {
    key,
    about: "mail" in item ? { store: item.store, seq: item.mail.seq } : item.followsSlept,
    place: place.kind,
    isOld: place.kind === "open" && place.old,
    since,
    refused,
    failed,
  };
}

export function sessionOf({ state, now }: World): unknown {
  const {
    name: _name,
    capabilities: _capabilities,
    version: _version,
    calls: _calls,
    attempts: _attempts,
    receipts: _receipts,
    atHost: _atHost,
    counters: _counters,
    movedAt: _movedAt,
    hostPause = 0,
    gapDemand,
    follows,
    mailbox,
    row,
    refusals,
    lanes,
    ...rest
  } = state;
  const {
    version: _listVersion,
    calls: _lists,
    debtCount: _debtCount,
    debts,
    askCount: _askCount,
    listAsk,
    news,
    listAnswers: _listAnswers,
    answeredCall: _answeredCall,
    savedNews: _savedNews,
    newsCount: _newsCount,
    hostQuestion,
    told,
    open,
    otherList,
    changes,
    ...topics
  } = follows;
  const { session: _session, version: _reading, identities, ...reading } = mailbox;
  return [
    rest,
    hostPause > now && hostPause,
    gapDemand !== undefined,
    {
      ...topics,
      isOpen: open !== undefined,
      hostQuestion: hostQuestion && {
        isByMark: hostQuestion.isByMark,
        list: hostQuestion.taken?.list,
        toldSince: hostQuestion.taken && toldSince(follows, hostQuestion.taken.savedNews),
      },
      told: [...told].map(([topic, { notice, list }]) => [
        topic,
        list,
        news.findIndex(({ id }) => id === notice),
      ]),
      otherList: otherList && { listSeq: otherList.listSeq },
      debts: { start: debts.start !== undefined, rights: debts.rights !== undefined },
      isAsked: listAsk !== undefined,
      news: news.map(({ endsAsk, ...entry }) => ({
        ...entry,
        endsAsk: endsAsk === undefined ? undefined : endsAsk === listAsk,
      })),
      changes: [...changes.values()].map((change) => ({
        ...change,
        until: change.until !== undefined && change.until > now ? change.until : undefined,
      })),
    },
    { ...reading, identities: [...identities].sort(([a], [b]) => (a < b ? -1 : 1)) },
    { entries: row.entries.map(entryOf), pausedAt: row.paused && row.answeredAt },
    [...refusals.pending].map(([id, refusal]) => ({
      id,
      store: refusal.store,
      spot: refusal.spot,
      reason: refusal.reason,
      pace: paceOf(refusal, now),
    })),
    [...refusals.reasons].sort(([a], [b]) => (a < b ? -1 : 1)),
    Object.values(lanes).map((lane) => paceOf(lane, now)),
  ];
}
