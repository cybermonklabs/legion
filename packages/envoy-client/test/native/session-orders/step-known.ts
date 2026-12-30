import type { Session } from "../../../src/native/session";
import { PUT_OFF_MS } from "../session-judge/facts";
import type { World } from "./world";

type Entry = Session["row"]["entries"][number];
type Pace = Session["lanes"]["list"];

const TRY_MS = 2 * 60_000;
/** Tells apart only the times that are not over yet. */
const notOver = (at: number | undefined, now: number): number | undefined =>
  at !== undefined && at > now ? at : undefined;

export function attemptOf(
  attempt: Session["attempts"][number],
  state: Session,
  now: number
): unknown {
  const { follows, mailbox } = state;
  const isAfterWait = attempt.pages >= (mailbox.wait?.page ?? 0);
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
          call >= (follows.newestList?.call ?? 0),
          toldSince(follows, savedNews),
        ],
        debts: {
          start: debts.start !== undefined && debts.start === follows.debts.start,
          rights: debts.rights !== undefined && debts.rights === follows.debts.rights,
        },
      };
    }
    case "mail": {
      const { moment, ...read } = attempt.read;
      const { otherStores, reads, readsFrom, storeFrom, tries, wait } = mailbox;
      return {
        kind: "mail",
        ...read,
        isAfterWait,
        relations: [
          moment === reads,
          moment > readsFrom,
          moment > storeFrom,
          wait !== undefined && moment < wait.read,
        ],
        ends: [...(otherStores ?? [])]
          .filter(([, since]) => moment > since)
          .map(([name]) => name)
          .sort(),
        until: notOver((tries.get(moment) ?? 0) + TRY_MS, now),
        isAfterGaps: attempt.call > (state.gapDemand ?? Number.POSITIVE_INFINITY),
      };
    }
    default: {
      const { call, pages, ...rest } = attempt;
      return { ...rest, isAfterWait };
    }
  }
}

/** @internal The removals whose notice was not saved when a call went out that saw this many saves: its answer ends none of them. */
export function toldSince({ told }: Session["follows"], savedNews: number): readonly string[] {
  return [...told].flatMap(([topic, { notice }]) => (savedNews < notice ? [topic] : []));
}

function paceOf(
  { wait, blockedAt, closedUntil, isElsewhere, isRepair, refused }: Pace,
  now: number
): unknown {
  return {
    isElsewhere,
    isRepair,
    refused,
    wait: wait && {
      isOpen: wait.call !== undefined,
      since: wait.since,
      missingSince: wait.missingSince,
      tries: wait.tries,
      until: Math.max(wait.until, now),
    },
    blockedAt,
    closedUntil: notOver(closedUntil, now),
  };
}

const byName = ([a]: readonly [string, unknown], [b]: readonly [string, unknown]) =>
  a < b ? -1 : 1;

function entryOf({ key, item, place, since, refused, failed }: Entry, now: number): unknown {
  return {
    key,
    about: "mail" in item ? { store: item.store, seq: item.mail.seq } : item.followsSlept,
    place: place.kind,
    isOld: place.kind === "open" && place.old,
    until: place.kind === "put-off" ? notOver(place.at + PUT_OFF_MS, now) : undefined,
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
    attempts,
    receipts: _receipts,
    atHost: _atHost,
    counters: _counters,
    movedAt: _movedAt,
    hostPause,
    putAside,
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
    answeredCall: _answeredCall,
    savedNews: _savedNews,
    newsCount: _newsCount,
    hostQuestion,
    told,
    open,
    otherList,
    changes,
    signInOut,
    newestList,
    ...topics
  } = follows;
  const {
    session: _session,
    reads: _reads,
    readsFrom: _readsFrom,
    storeFrom: _storeFrom,
    pages: _pages,
    tries,
    identities,
    leftStores,
    otherStores,
    wait,
    ...reading
  } = mailbox;
  const isWaitKept =
    wait !== undefined &&
    (wait.until > now ||
      attempts.some((one) => one.kind === "mail" && one.read.moment < wait.read));
  return [
    rest,
    notOver(hostPause, now),
    [...putAside].filter(([, since]) => now < since + PUT_OFF_MS).sort(byName),
    gapDemand !== undefined,
    {
      ...topics,
      newestList: newestList?.id,
      isOpen: open !== undefined,
      isStartOut: signInOut !== undefined && signInOut === debts.start,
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
        until: notOver(change.until, now),
      })),
    },
    {
      ...reading,
      otherStores: [...(otherStores?.keys() ?? [])].sort(),
      tries: [...tries.values()].flatMap((at) => notOver(at + TRY_MS, now) ?? []).sort(),
      identities: [...identities].sort(byName),
      leftStores: [...leftStores].sort(byName),
      wait: isWaitKept && { store: wait.store, until: notOver(wait.until, now) },
    },
    row.entries.map((entry) => entryOf(entry, now)),
    [...refusals.pending].map(([id, refusal]) => ({
      id,
      store: refusal.store,
      spot: refusal.spot,
      reason: refusal.reason,
      pace: paceOf(refusal, now),
    })),
    [...refusals.reasons].sort(byName),
    Object.values(lanes).map((lane) => paceOf(lane, now)),
  ];
}
