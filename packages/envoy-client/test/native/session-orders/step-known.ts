import { shownAt } from "../../../src/native/mailbox";
import type { Session } from "../../../src/native/session";
import { namingOf } from "../../../src/native/session-state";
import { PUT_OFF_MS } from "../session-judge/facts";
import type { World } from "./world";

type Entry = Session["row"]["entries"][number];
type Pace = Session["lanes"]["list"];
type Elsewhere = Session["elsewhere"][number];
type Rights = Session["follows"]["under"];

const TRY_MS = 2 * 60_000;
const SAME_RIGHTS_MS = 10 * 60_000;
export const notOver = (at: number | undefined, now: number): number | undefined =>
  at !== undefined && at > now ? at : undefined;

function growsPause(
  { elsewhere }: Session,
  call: number,
  naming: Pick<Elsewhere, "kind" | "store"> | undefined
): boolean {
  const pause = elsewhere.find(
    ({ kind, store }) => kind === naming?.kind && store === naming.store
  );
  return pause === undefined || call > pause.calls;
}

const keptWaits = ({ attempts, mailbox }: Session, now: number): Session["mailbox"]["waits"] =>
  mailbox.waits.filter(
    ({ read, until }) =>
      until > now || attempts.some((one) => one.kind === "mail" && one.read.moment < read)
  );

/** @internal Which of them came before this many pages had come, so that the answer to a call from then can end them. */
export const isAfterWaits = (state: Session, pages: number, now: number): readonly boolean[] =>
  keptWaits(state, now).map(({ page }) => pages >= page);

/** @internal A try that a newer one or another mailbox has made needless. Its answer counts only for the mailbox that it names, and for
 * the wait that it names for a refused message. */
export function pastOf(call: number, state: Session, now: number): unknown {
  const past = state.past.get(call);
  if (past === undefined || past.until <= now) return undefined;
  const { attempt, until } = past;
  const naming = namingOf(attempt);
  return {
    naming,
    refuses: attempt.kind === "refuse" ? attempt.messageId : undefined,
    until,
    isAfterWait: isAfterWaits(state, attempt.pages, now),
    growsPause: growsPause(state, call, naming),
  };
}

export function attemptOf(
  attempt: Session["attempts"][number],
  state: Session,
  now: number
): unknown {
  const { follows, mailbox } = state;
  const isAfterWait = isAfterWaits(state, attempt.pages, now);
  switch (attempt.kind) {
    case "list": {
      const { call, version, changes, debts, savedNews, sentAt, over, ...list } = attempt.list;
      return {
        ...list,
        over,
        sentAt: over === undefined || over === follows.under.own?.context_id ? undefined : sentAt,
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
      const { doubted, otherStores, reads, readsFrom, storeFrom, tries } = mailbox;
      return {
        kind: "mail",
        ...read,
        isAfterWait,
        relations: [
          moment === reads,
          moment > readsFrom,
          doubted.has(moment),
          moment > storeFrom,
          ...keptWaits(state, now).map(({ read: named }) => moment < named),
        ],
        ends: [...(otherStores ?? [])]
          .filter(([, since]) => moment > since)
          .map(([name]) => name)
          .sort(),
        until: notOver((tries.get(moment) ?? 0) + TRY_MS, now),
        isAfterGaps: attempt.call > (state.gapDemand ?? Number.POSITIVE_INFINITY),
        growsPause: growsPause(state, attempt.call, namingOf(attempt)),
      };
    }
    default: {
      const { call, pages, ...rest } = attempt;
      return { ...rest, isAfterWait, growsPause: growsPause(state, call, namingOf(attempt)) };
    }
  }
}

/** @internal The removals whose notice was not saved when a call went out that saw this many saves: its answer ends none of them. */
export function toldSince({ told }: Session["follows"], savedNews: number): readonly string[] {
  return [...told].flatMap(([topic, { notice }]) => (savedNews < notice ? [topic] : []));
}

function paceOf({ wait, hold, closedUntil, refused }: Pace, now: number): unknown {
  return {
    hold,
    refused,
    wait: wait && {
      isOpen: wait.call !== undefined,
      since: wait.since,
      missingSince: wait.missingSince,
      tries: wait.tries,
      until: Math.max(wait.until, now),
    },
    closedUntil: notOver(closedUntil, now),
  };
}

function rightsOf({ own, list, signingIn, stored, lapsed, retry }: Rights, now: number): unknown {
  return {
    own: own?.context_id,
    list,
    signingIn,
    stored: [...stored]
      .flatMap(([pair, at]) => (now < at + SAME_RIGHTS_MS ? [[pair, at] as const] : []))
      .sort(byName),
    lapsed,
    retry: retry && { ...retry, until: Math.max(retry.until, now) },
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

export function sessionOf({ state, now }: Pick<World, "state" | "now">): unknown {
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
    elsewhere,
    past: _past,
    listRow,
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
    changedCall: _changedCall,
    savedNews: _savedNews,
    newsCount: _newsCount,
    hostQuestion,
    told,
    open,
    otherList,
    changes,
    signInOut,
    newestList,
    under,
    projects,
    ...topics
  } = follows;
  const {
    session: _session,
    reads: _reads,
    readsFrom: _readsFrom,
    doubted: _doubted,
    storeFrom: _storeFrom,
    pages: _pages,
    tries,
    identities,
    leftStores,
    otherStores,
    waits: _waits,
    passed,
    ...reading
  } = mailbox;
  const passedOf = ({ since = -1, ...one }: (typeof passed)[number]) => ({
    ...one,
    reads: attempts.filter((open) => open.kind === "mail" && open.read.moment <= since).length,
  });
  return [
    rest,
    {
      gone: [...listRow.gone].sort(),
      tries: Math.min(listRow.tries, 4),
      answered: listRow.answered,
      pace: listRow.pace && paceOf(listRow.pace, now),
      rested: listRow.rested,
      tried: [...listRow.tried].sort(),
      parts: [...listRow.parts].sort(),
    },
    elsewhere
      .map(({ kind, store, tries, until }) => ({ kind, store, tries, until: notOver(until, now) }))
      .sort((a, b) => (`${a.kind} ${a.store}` < `${b.kind} ${b.store}` ? -1 : 1)),
    notOver(hostPause, now),
    [...putAside].filter(([, since]) => now < since + PUT_OFF_MS).sort(byName),
    gapDemand !== undefined,
    {
      ...topics,
      projects: {
        isUnsaved: projects.isUnsaved,
        losses: projects.record.losses.map(({ project, until }) => [project, until !== undefined]),
        notices: projects.notices.map(({ kind, ...word }) => [
          kind,
          "project" in word ? word.project : undefined,
        ]),
      },
      under: rightsOf(under, now),
      newestList: newestList?.id,
      isOpen: open !== undefined,
      isStartOut: signInOut !== undefined && signInOut === debts.start,
      hostQuestion: hostQuestion && {
        isByMark: hostQuestion.isByMark,
        list: hostQuestion.taken?.list,
        context: hostQuestion.taken?.context_id,
        own: hostQuestion.taken?.own?.context_id,
        toldSince: hostQuestion.taken && toldSince(follows, hostQuestion.taken.savedNews),
      },
      told: [...told].map(([topic, { notice, list }]) => [
        topic,
        list,
        news.findIndex(({ id }) => id === notice),
      ]),
      otherList: otherList && { listSeq: otherList.listSeq, write: otherList.write },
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
      passed: passed.map(passedOf),
      leftStores: [...leftStores]
        .map(([name, all]) => [name, all.map(passedOf)] as const)
        .sort(byName),
      waits: keptWaits(state, now).map(({ store, until }) => ({
        store,
        until: notOver(until, now),
      })),
    },
    row.entries.map((entry) => entryOf(entry, now)),
    [...refusals.pending].map(([id, refusal]) => ({
      id,
      store: refusal.store,
      spot: shownAt(mailbox, id),
      reason: refusal.reason,
      pace: paceOf(refusal, now),
    })),
    [...refusals.reasons].sort(byName),
    [...refusals.closed].filter(([, until]) => now < until).sort(byName),
    Object.values(lanes).map((lane) => paceOf(lane, now)),
  ];
}
