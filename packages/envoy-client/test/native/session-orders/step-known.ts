import type { Session } from "../../../src/native/session";
import type { World } from "./world";

type Entry = Session["row"]["entries"][number];
type Pace = Session["lanes"]["list"];
export function attemptOf(attempt: Session["attempts"][number], state: Session): unknown {
  const { follows, mailbox } = state;
  switch (attempt.kind) {
    case "list": {
      const { call, version, changes, ...list } = attempt.list;
      return {
        ...list,
        changes: changes.map(({ id, before, wasFollowed }) => [id, before, wasFollowed]),
        relations: [
          version === follows.version,
          call > follows.answeredCall,
          call > (follows.otherList?.after ?? 0),
          call === follows.open?.call,
        ],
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

function paceOf({ wait, blockedAt }: Pace, now: number): unknown {
  return {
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
    listAnswers: _listAnswers,
    answeredCall: _answeredCall,
    newsCount: _newsCount,
    open,
    otherList,
    changes,
    ...topics
  } = follows;
  const { session: _session, version: _reading, done, ...reading } = mailbox;
  return [
    rest,
    hostPause > now && hostPause,
    gapDemand !== undefined,
    {
      ...topics,
      isOpen: open !== undefined,
      otherList: otherList !== undefined,
      changes: [...changes.values()].map((change) => ({
        ...change,
        until: change.until !== undefined && change.until > now ? change.until : undefined,
      })),
    },
    { ...reading, done: [...done].sort(([a], [b]) => (a < b ? -1 : 1)) },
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
