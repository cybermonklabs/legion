import { repeatUntil, saysAgain } from "./confirming";
import { LONGEST_PART } from "./elsewhere";
import { type Facts, PUT_OFF_MS, UNREAD, unansweredMs } from "./facts";
import { isUnread } from "./mailbox";
import type { ListsInRow, Row } from "./overtaken";
import { isPassed } from "./page-place";
import { type Moment, savedSince } from "./removals";
import { callKey } from "./types";
import { waitName, waitUntil } from "./waits";

const waitsBefore = ({ waits }: Pick<Facts, "waits">, sent: Moment): readonly unknown[] =>
  [...waits].flatMap(([key, wait]) =>
    wait.nth !== undefined && wait.nth <= sent.waits ? [[waitName(key), waitUntil(wait)]] : []
  );

const LONGEST_PAUSE_MS = 30_000;

const rowText = (row: Row): unknown => ({
  ...row,
  tries: Math.min(row.tries, 5),
  least: Math.min(row.least, 5),
});

const inRowText = (
  { asked, answers, rests, since = Infinity }: ListsInRow,
  now: number
): unknown => ({
  asked: [...asked].sort(),
  answers: Math.min(answers, 3),
  rests: Math.min(rests, 3),
  since: since + LONGEST_PAUSE_MS * 1.25 <= now ? 0 : since,
});

/** @internal All facts enter the key; running call numbers stand by their order among calls still referenced. */
export function textOf(
  facts: Facts,
  now: number,
  calls: ReadonlyMap<number, string>,
  matters: (id: string) => boolean,
  isGapOpen: (name: string) => boolean
): unknown {
  const names = new Map(calls);
  for (const [call, asked] of facts.open)
    if (!names.has(call)) names.set(call, `out ${asked.request.verb} ${names.size}`);
  const newerThan = (than: number) =>
    [...names].filter(([call]) => call > than).map(([, name]) => name);
  const byName = ([a]: readonly [string, unknown], [b]: readonly [string, unknown]) =>
    a < b ? -1 : a > b ? 1 : 0;
  const openKeys = new Set([...facts.open.values()].map(({ request }) => callKey(request)));
  return {
    ...facts,
    link: undefined,
    rights: undefined,
    causes: undefined,
    progress: undefined,
    newest: newerThan(facts.newest),
    listObservations: facts.listObservations.map((one) => ({ ...one, call: newerThan(one.call) })),
    signIn: newerThan(facts.signIn),
    ending: facts.ending && { ...facts.ending, heard: newerThan(facts.ending.heard) },
    movedAt: newerThan(facts.movedAt),
    storeFrom: newerThan(facts.storeFrom),
    pagedAt: newerThan(facts.pagedAt),
    isUnread: isUnread(facts),
    overtaken: {
      ...facts.overtaken,
      known: [...facts.overtaken.known].sort(),
      changed: rowText(facts.overtaken.changed),
      lost: rowText(facts.overtaken.lost),
      inRow: inRowText(facts.overtaken.inRow, now),
    },
    doubts: [...facts.doubts].sort(byName).map(([name, at]) => [name, newerThan(at)]),
    reached: facts.reached < facts.highestHeard && facts.reached,
    toldOff: [...facts.toldOff].sort(),
    toldOn: [...facts.toldOn].sort(),
    spots: [...facts.spots].filter((spot) => !isPassed(facts, spot)).sort(),
    deferred: [...facts.deferred]
      .sort(byName)
      .map(([topic, { from, until, isOver }]) => [
        topic,
        from > now ? from : 0,
        until > now ? until : 0,
        isOver,
      ]),
    resolveAfter: facts.resolveAfter === undefined ? undefined : newerThan(facts.resolveAfter),
    invalidatedThrough: newerThan(facts.invalidatedThrough),
    noList: facts.noList === undefined ? undefined : newerThan(facts.noList),
    listResetThrough: newerThan(facts.listResetThrough),
    startNeededAfter:
      facts.startNeededAfter === undefined ? undefined : newerThan(facts.startNeededAfter),
    gapsAtChange: [...facts.gapsAtChange].sort(),
    lostLists: facts.lostLists.map((loss) => ({
      ...loss,
      savedBefore: [...loss.savedBefore].sort(),
      at: newerThan(loss.at),
    })),
    open: [...facts.open].map(([call, asked]) => ({
      ...asked,
      id: asked.id === UNREAD,
      moment:
        asked.request.verb === "list"
          ? savedSince(facts.removals, asked.moment)
          : waitsBefore(facts, asked.moment),
      wishes: [...asked.wishes],
      need: newerThan(asked.need),
      again: [...asked.again].sort(),
      call: names.get(call),
      link: asked.link === facts.link,
      rights: asked.rights === facts.rights,
    })),
    waits: [...facts.waits]
      .filter(([, wait]) => waitUntil(wait) > now)
      .map(([key, wait]) => [
        waitName(key),
        {
          call: newerThan(wait.call),
          until: waitUntil(wait),
          target: wait.target,
          isPast: wait.isPast,
        },
      ]),
    namedWaits: undefined,
    refusedReads: {
      tries: Math.min(facts.refusedReads.tries, 5),
      least: Math.min(facts.refusedReads.least, 5),
      at: facts.refusedReads.at,
      link: facts.refusedReads.link === facts.link,
    },
    elsewhere: [...facts.elsewhere]
      .sort(byName)
      .map(([name, { at, last, least, most, newest, link }]) => [
        name,
        (link === facts.link || name.startsWith("mail ")) &&
          Math.max(at, now - 30_000 * LONGEST_PART),
        Math.min(least, 4),
        Math.min(most, 4),
        newerThan(newest),
        newerThan(last),
      ]),
    bad: [...facts.bad].sort(byName).map(([key, call]) => [key, newerThan(call)]),
    isListMalformed: facts.isListMalformed,
    freed: [...facts.freed].sort(),
    answeredCalls: [...facts.answeredCalls]
      .filter(([key]) => openKeys.has(key))
      .map(([key, call]) => [key, newerThan(call)]),
    page: facts.page && { ...facts.page, call: newerThan(facts.page.call) },
    otherLogAt: newerThan(facts.otherLogAt),
    claimed: facts.taken.has(facts.claimed ?? "") ? undefined : facts.claimed,
    openAt: facts.openAt === undefined ? undefined : newerThan(facts.openAt),
    receipts: {
      sent: facts.receipts.sent,
      isAnswered: facts.receipts.isAnswered,
      lower: Math.min(facts.receipts.lower, 4),
      lowerAt: facts.receipts.lower > 0 ? facts.receipts.lowerAt : undefined,
      lowerSince: facts.receipts.lower > 0 ? facts.receipts.lowerSince : undefined,
      isBeforeAnew: [...facts.open.values()].flatMap(({ at, request }) =>
        request.verb === "receipt" ? [at < facts.receipts.anewAt] : []
      ),
      low: facts.receipts.low && {
        ...facts.receipts.low,
        tries: Math.min(facts.receipts.low.tries, 4),
        most: Math.min(facts.receipts.low.most, 4),
      },
    },
    storedList: facts.storedList && {
      ...facts.storedList,
      call: newerThan(facts.storedList.call),
      rights: facts.storedList.rights === facts.rights,
    },
    firstList: facts.firstList && {
      ...facts.firstList,
      rights: facts.firstList.rights === facts.rights,
    },
    left: [...facts.left].sort(),
    heardBefore: [...facts.heardBefore].sort(byName),
    copies: facts.copies
      .filter(({ copy }) => matters(copy.message_id))
      .map((one) => ({
        ...one,
        call: one.call === undefined ? "live" : newerThan(one.call),
        signIn: newerThan(one.signIn),
        link: one.link === facts.link,
      })),
    settled: [...facts.settled].filter(matters).sort(),
    completed: [...facts.completed].filter(matters).sort(),
    namedDone: [...facts.namedDone].filter(matters).sort(),
    highestById: [...facts.highestById].filter(([id]) => matters(id)).sort(byName),
    heard: [...facts.heard]
      .filter(([id]) => matters(id) && !facts.passed.has(id))
      .sort(byName)
      .map(([id, heard]) => ({
        ...heard,
        id,
        call: heard.call === undefined ? "live" : names.get(heard.call),
        after: heard.after >= facts.had.since,
        isDropped: (heard.call ?? 0) < facts.forgottenThrough,
        link: heard.link === facts.link,
        rights: heard.rights === facts.rights,
        behind: heard.behind.filter(isGapOpen),
      })),
    taken: [...facts.taken]
      .filter(([id]) => matters(id))
      .sort(byName)
      .map(([id, taken]) => ({
        ...taken,
        id,
        link: taken.link === facts.link,
      })),
    dropped: [...facts.dropped]
      .filter(([, { id }]) => matters(id))
      .sort(byName)
      .map(([name, { at, ...one }]) => [name, { ...one, at: newerThan(at) }]),
    shownAway: [...facts.shownAway]
      .filter(([, { seq, store }]) => store !== facts.store || seq > facts.confirmedPlace)
      .sort(byName),
    passed: [...facts.passed].filter(matters).sort(),
    had: {
      store: facts.had.store,
      seq: facts.had.seq,
      by: [...names]
        .filter(([call]) => call >= facts.had.since && call > facts.had.last)
        .map(([, name]) => name),
    },
    leftOut: facts.leftOut.filter(({ at }) => at + PUT_OFF_MS >= now),
    putOff: [...facts.putOff].map(([name, at]) => [name, Math.max(at, now - PUT_OFF_MS)]),
    newestRead: newerThan(facts.newestRead - 1),
    newestListCall: newerThan(facts.newestListCall),
    pastStarts: [...facts.pastStarts].flatMap(([call, { until }]) =>
      until > now ? [[newerThan(call), call > facts.newestListCall, until]] : []
    ),
    droppedThrough: facts.droppedThrough > 0 && newerThan(facts.droppedThrough - 1),
    forgottenThrough: undefined,
    gaps: [...facts.gaps].sort(byName),
    namedGaps: [...facts.namedGaps].sort(),
    sent: [...facts.sent]
      .filter(
        ([name, sent]) =>
          sent.causes === facts.causes &&
          sent.progress === facts.progress &&
          now - sent.at < unansweredMs(name)
      )
      .map(([name, sent]) => ({ verb: name.split("/")[0], request: sent.request, at: sent.at })),
    slept: {
      ...facts.slept,
      after: facts.slept.after !== undefined && newerThan(facts.slept.after),
      from: facts.slept.from !== undefined && newerThan(facts.slept.from),
      gaps: [...facts.slept.gaps].filter(([name, word]) => word === "has to" || isGapOpen(name)),
      early: [...facts.slept.early].filter(isGapOpen).sort(),
    },
    refusals: { due: facts.refusals.due, settled: [...facts.refusals.settled].sort() },
    removals: {
      told: [...facts.removals.told].sort(byName).map(([topic, { id, ...removal }]) => ({
        ...removal,
        namedAt: undefined,
        topic,
        savedAt: removal.savedAt !== undefined,
        isDue: facts.removals.due.some((one) => one.id === id),
      })),
      due: facts.removals.due.map(({ topic, reason }) => [topic, reason]),
      words: [...facts.removals.words].sort(byName).map(([topic, { isOwed }]) => [topic, isOwed]),
    },
    beats: undefined,
    saves: undefined,
    listAnswers: undefined,
    trying: [...facts.trying].sort(),
    waitingList: facts.waitingList && {
      ...facts.waitingList,
      sent: savedSince(facts.removals, facts.waitingList.sent),
    },
    stands: [...facts.stands].sort(byName),
    signedAt: facts.signedAt > (facts.stands.get("mail") ?? now) && facts.signedAt,
    broughtGaps: [...facts.broughtGaps].filter(isGapOpen).sort(),
    fullGaps: [...facts.fullGaps].sort(),
    fullOn: facts.fullOn === undefined ? undefined : facts.fullOn === facts.link,
    signedInOn: facts.signedInOn === facts.link,
    confirming: {
      tries: Math.min(facts.confirming.tries, 4),
      at: Math.max(facts.confirming.at, now - LONGEST_PAUSE_MS),
      link: facts.confirming.link === facts.link,
      isForeign: facts.confirming.isForeign,
      hasChanged: facts.confirming.hasChanged,
      isFree: facts.confirming.isFree,
      repeats: [...facts.confirming.repeats]
        .flatMap(([topic, { tries }]) => {
          const until = repeatUntil(facts, topic);
          return until > now ? [[topic, { tries: Math.min(tries, 4), until }] as const] : [];
        })
        .sort(byName),
      newer: [...facts.removals.words].flatMap(([topic, { savedAt }]) =>
        savedAt > facts.confirming.through ? [topic] : []
      ),
      again: [...facts.removals.words.keys()].filter((topic) => saysAgain(facts, [topic])).sort(),
    },
    otherNamedAt: facts.otherNamedAt === undefined ? undefined : newerThan(facts.otherNamedAt),
    lacking: {
      open: [...facts.lacking.open].sort(),
      saved: [...facts.lacking.saved].sort(),
      due: facts.lacking.due,
      lost: [...facts.lacking.lost].sort(),
    },
    burst:
      facts.burst.at === now
        ? {
            calls: facts.burst.calls,
            lists: facts.burst.causes === facts.causes ? facts.burst.lists : 0,
            carried: [...facts.burst.carried].sort(),
            parts: [...facts.burst.parts].sort(),
          }
        : 0,
  };
}

/** @internal What the answer to this heartbeat can still say of the list, the removals and the waits of pages. */
export function beatText(facts: Facts, beat: number): unknown {
  const { beats, listAnswers, removals } = facts;
  const sent = beats.get(beat);
  return (
    sent !== undefined && [
      waitsBefore(facts, sent),
      sent.answers === listAnswers && savedSince(removals, sent),
    ]
  );
}
