import type { ClientStart, RunVerb, SessionRunOutside, TopicChange } from "../client";
import type { Flaw } from "./flaws";
import type { Client, Lane, ListState, MailState, Waiting } from "./state";

export function newLane(verb: RunVerb): Lane {
  return {
    verb,
    open: undefined,
    step: 0,
    pausedUntil: 0,
    namedUntil: 0,
    waitsForBeat: false,
  };
}

function newMail(): MailState {
  return {
    mailboxId: undefined,
    pastMailboxes: new Set(),
    number: undefined,
    numberMost: 0,
    reach: 0,
    hasPage: false,
    reading: 0,
    readNotBefore: 0,
    isReset: false,
    queue: [],
    more: false,
    isCut: false,
    open: new Map(),
    rest: new Map(),
    notNows: new Map(),
    handled: new Set(),
    refused: new Set(),
    refusals: new Map(),
    rows: [],
    throughs: [],
    gapHolds: [],
    answered: undefined,
    sentHighest: 0,
    repairStep: 0,
    repairUntil: 0,
    gapsSaved: new Set(),
    gapsOwed: new Map(),
    gapsHeardAt: undefined,
    lastReceiptAt: 0,
    isReceiptGood: false,
    newest: undefined,
    highestGiven: 0,
    toldLast: false,
    owesReadAt: undefined,
    cameLive: 0,
    cameByPage: 0,
    droppedLive: 0,
    reads: {},
    placeMovedAt: undefined,
  };
}

function newList(start: ClientStart, now: number): ListState {
  const { savedList } = start;
  return {
    at: savedList?.at,
    base: savedList?.at,
    topics: savedList?.topics,
    context: undefined,
    listId: undefined,
    owesStart: true,
    owesRights: true,
    isNew: start.isNew,
    heardLog: undefined,
    pastLogs: new Set(),
    threshold: undefined,
    changes: start.changes.map((change) => waiting(change, now)),
    laterUntil: new Map(),
    words: new Set(),
    removals: new Map(),
    recovery: undefined,
    isAsking: false,
    isWanted: false,
    above: undefined,
    isReopened: false,
    awaitsLaterSave: false,
    holdsReads: false,
    readsCountFrom: 0,
    passiveStoredAt: new Map(),
    passiveNotBefore: 0,
    alone: [],
    hasMark: start.listWasAsked,
    isMarkOver: false,
    markGaps: new Set(),
    lastAnswerAt: 0,
    losses: new Map(Object.entries(readLosses(start.projectRecord))),
    saves: [],
    isSaving: false,
    savesNotBefore: 0,
    starts: new Set(),
    isCallOpen: false,
    calls: 0,
    adding: new Set(),
    passiveStep: 0,
  };
}

function readLosses(record: string | undefined): Record<string, number> {
  return record === undefined ? {} : JSON.parse(record);
}

export function waiting(change: TopicChange, now: number): Waiting {
  return { change, since: now, isSettled: false, isTold: false };
}

export function newClient(
  outside: SessionRunOutside,
  start: ClientStart,
  flaw: Flaw | undefined
): Client {
  return {
    outside,
    start,
    flaw,
    rights: start.rights,
    connection: undefined,
    isGone: false,
    requests: 0,
    lanes: {
      heartbeat: newLane("heartbeat"),
      list: newLane("list"),
      mail: newLane("mail"),
      receipt: newLane("receipt"),
    },
    hasBeat: false,
    lastBeatAt: 0,
    confirmedAt: undefined,
    nothingMissingAt: undefined,
    unfit: new Set(),
    troubles: new Map(),
    hasToldSilence: false,
    silentTopics: new Set(),
    mail: newMail(),
    list: newList(start, outside.clock.now()),
    closing: undefined,
    wakeAt: Number.POSITIVE_INFINITY,
  };
}
