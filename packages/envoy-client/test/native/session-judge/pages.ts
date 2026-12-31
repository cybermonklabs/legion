import type { SessionMailPage } from "@legion/contracts/envoy-native";
import { isToldByList } from "./answer-gaps";
import { SESSION } from "./context";
import { goneOver, type ObservedCopy, shownIn } from "./dropped";
import type { Facts } from "./facts";
import { fullPageFacts, isOwnLoss } from "./full-page";
import { gapName, type Host } from "./host";
import type { Seen } from "./judge";
import { knownDone, movesTo, OTHER_MAILBOX, takenAgain } from "./mailbox";
import { NO_REFUSED_READS } from "./nothing";
import { crossesGaps } from "./page-gaps";
import { lowerPlace, toldSpots } from "./page-place";
import type { Moment } from "./removals";
import type { SessionRequest } from "./types";
import { namedWait, waitsStill } from "./waits";

type MailRequest = Extract<SessionRequest, { verb: "mail" }>["request"];

/** @internal A page from the service's own place passes over what it no longer shows, but for what the host has open. A later one does so
 * for what was shown before another mailbox was the present one, as far as it goes. */
function passesOver(
  facts: Facts,
  page: SessionMailPage,
  { open }: Host,
  { after }: MailRequest
): Facts {
  const from = after.get(SESSION);
  const through = page.through.get(SESSION)?.seq ?? 0n;
  const shown = new Set(page.copies.map(({ seq }) => seq));
  const shownIds = new Set(page.copies.map(({ message_id }) => message_id));
  const isPassed = (id: string, store: string | undefined, seq: bigint) =>
    store === page.mailbox_id && seq <= through && !open.some(({ name }) => name === id);
  const putOff = new Map(
    [...facts.putOff].filter(([id]) => {
      const heard = facts.heard.get(id);
      const isShown = from !== undefined || shownIds.has(id);
      return isShown || !isPassed(id, heard?.store, heard?.seq ?? 0n);
    })
  );
  const leftOut = [...facts.putOff].flatMap(([id, at]) => {
    const seq = facts.heard.get(id)?.seq;
    return putOff.has(id) || seq === undefined ? [] : [{ id, seq, at }];
  });
  return {
    ...facts,
    putOff,
    leftOut: [...facts.leftOut, ...leftOut],
    copies: facts.copies.filter(
      ({ isPast, store, copy: { message_id, seq } }) =>
        shown.has(seq) ||
        !(from === undefined || (isPast && seq > from)) ||
        !isPassed(message_id, store, seq)
    ),
  };
}

/** @internal What a read has named as gone over, a page does not bring once more. */
const aboveRead = (page: SessionMailPage, { after }: MailRequest): SessionMailPage => ({
  ...page,
  copies: page.copies.filter(({ seq }) => seq > (after.get(SESSION) ?? -1n)),
});

/** @internal Whether no gap of the own record is left behind this page. A copy that is given again shows nothing of that. */
function isPastGaps(
  { copies, more, retry_after_ms: wait, through }: SessionMailPage,
  { after }: MailRequest
): boolean {
  const end = through.get(SESSION)?.seq;
  const from = after.get(SESSION);
  if (end === undefined) return false;
  return copies.length > 0 || (from !== undefined && end > from) || !(more || wait !== undefined);
}

/** @internal What a page has shown, for the place that it holds. */
export const wordsOf = ({ copies, mailbox_id: store }: SessionMailPage) =>
  copies.map(({ message_id: id, seq }) => ({ store, seq, id }));

/** @internal A page of a read from before the sign-in of a recovery or from before the library went on to its mailbox, and one
 * of another try of a read that has its page, gives nothing and moves nothing. It still says which numbers a message has and
 * how far the mailbox goes, a wait that it names counts, and what it shows holds the place. */
function droppedFacts(facts: Facts, call: number, page: SessionMailPage, now: number): Facts {
  const { copies, gaps, mailbox_id: store } = page;
  const highestById = new Map(facts.highestById);
  let highestHeard = page.through.get(SESSION)?.seq ?? 0n;
  let { completed, taken } = facts;
  for (const { message_id: id, seq } of copies) {
    if (seq > highestHeard) highestHeard = seq;
    completed = knownDone({ completed, taken }, id);
    taken = takenAgain({ taken, highestById }, id, { store, seq });
    const highest = highestById.get(id);
    if (highest?.store !== store || highest.seq < seq) highestById.set(id, { store, seq });
  }
  return {
    ...facts,
    completed,
    taken,
    dropped: shownIn(facts, wordsOf(page)),
    highestById,
    highestHeard: highestHeard > facts.highestHeard ? highestHeard : facts.highestHeard,
    broughtGaps: new Set([...facts.broughtGaps, ...gaps.map(gapName)]),
    ...namedWait(facts, call, page, now),
  };
}

/** @internal The page of an older try comes after that of a newer one. */
export function lateFacts(
  facts: Facts,
  call: number,
  given: SessionMailPage,
  read: MailRequest,
  { host, now }: Pick<Seen, "host" | "now">
): Facts {
  if (given.gaps_full) return fullPageFacts(facts, call, given, { host, isLate: true, now });
  const { after, mailbox_id: named } = read;
  const page = aboveRead(given, read);
  if (page.mailbox_id !== facts.store)
    return {
      ...facts,
      dropped: shownIn(facts, wordsOf(page)),
      ...namedWait(facts, call, page, now),
      openAt: named === undefined && !after.has(SESSION) ? facts.newest : facts.openAt,
    };
  const crossed = crossesGaps(facts, page);
  return droppedFacts(after.has(SESSION) ? crossed : lowerPlace(crossed, page), call, page, now);
}

export function pageFacts(
  facts: Facts,
  call: number,
  given: SessionMailPage,
  {
    now,
    host,
    read,
    sent,
  }: {
    readonly now: number;
    readonly host: Host;
    readonly read: MailRequest;
    readonly sent: Moment;
  }
): Facts {
  const isOtherTry =
    given.mailbox_id === facts.store && facts.pageThrough !== undefined && call <= facts.pagedAt;
  const isBeforeReset = call < facts.droppedThrough;
  const isEnded = call <= facts.invalidatedThrough || isOtherTry || isBeforeReset;
  if (given.gaps_full) {
    const isLate = isEnded || call <= facts.movedAt;
    return fullPageFacts(facts, call, given, { host, isLate, now });
  }
  const page = aboveRead(given, read);
  const isAnew = !read.after.has(SESSION);
  const { doubts, movedAt } = facts;
  const isPassedOver =
    call <= movedAt || (call <= facts.invalidatedThrough && page.mailbox_id !== facts.store);
  const isOpen = doubts.size === 0 ? facts.pageThrough === undefined : call > facts.pagedAt;
  const leads = isAnew && read.mailbox_id === undefined && isOpen && call > movedAt;
  const crossed = crossesGaps(facts, page);
  const told = { ...crossed, spots: toldSpots(crossed, page) };
  const lowered = isAnew ? lowerPlace(told, page) : told;
  if (
    (facts.left.has(page.mailbox_id) && !leads) ||
    (isPassedOver && page.mailbox_id !== facts.store)
  )
    return {
      ...lowered,
      dropped: shownIn(lowered, wordsOf(page)),
      ...namedWait(facts, call, page, now),
    };
  if (isPassedOver || isEnded) return droppedFacts(lowered, call, page, now);
  const moved = movesTo(lowered, page.mailbox_id, leads);
  const isMoved = moved.store !== lowered.store;
  const storeFrom = isMoved ? call : lowered.storeFrom;
  const current = passesOver(moved, page, host, read);
  const { link, rights } = current;
  const heard = new Map(
    [...current.heard].map(([id, one]) => [
      id,
      isAnew && one.call === undefined ? { ...one, after: -1 } : one,
    ])
  );
  let taken = new Map(current.taken);
  let { completed } = current;
  const highestById = new Map(current.highestById);
  const store = page.mailbox_id;
  const behind = page.gaps.map(gapName);
  let { copies } = current;
  for (const copy of page.copies) {
    const { message_id: id, seq } = copy;
    completed = knownDone({ completed, taken }, id);
    taken = new Map(takenAgain({ taken, highestById }, id, { store, seq }));
    const highest = highestById.get(id);
    if (highest?.store !== store || highest.seq < seq) highestById.set(id, { store, seq });
    heard.set(id, {
      store,
      seq,
      link,
      rights,
      call,
      after: call,
      behind: taken.has(id) ? [] : behind,
    });
    const isSame = (one: ObservedCopy) => one.store === store && one.copy.seq === seq;
    copies = copies.some(isSame)
      ? copies.map((one) => (isSame(one) ? { ...one, link, isPutOff: false, isPast: false } : one))
      : [
          ...copies,
          { store, copy, call, link, signIn: current.signIn, isPutOff: false, isPast: false },
        ];
    const known = taken.get(id);
    if (known !== undefined && known.confirmed === undefined && known.store !== store)
      taken.set(id, { ...known, store, seq, link: OTHER_MAILBOX, from: known.from ?? known.store });
    if (known?.store === store && seq > current.confirmedPlace && completed.has(id))
      taken.set(id, { store, seq: known.seq, link: known.link });
  }
  const through = page.through.get(SESSION);
  const pageThrough =
    through === undefined
      ? current.pageThrough
      : current.pageThrough === undefined || through.seq >= current.pageThrough.seq
        ? through
        : current.pageThrough;
  const stillDoubted = new Map([...doubts].filter(([name, at]) => name !== store && at >= call));
  let next: Facts = {
    ...current,
    heard,
    taken,
    completed,
    copies,
    highestById,
    dropped: goneOver(current.dropped, {
      store,
      call,
      after: read.after.get(SESSION) ?? -1n,
      through: through?.seq ?? -1n,
      shown: new Set(page.copies.map(({ message_id }) => message_id)),
      open: new Map(host.open.map(({ name }) => [name, facts.taken.get(name)?.store])),
    }),
    pageThrough,
    page: { call, page },
    storeFrom,
    freed: isMoved
      ? new Set([...current.bad.keys()].filter((key) => key.startsWith("refuse/")))
      : current.freed,
    pagedAt: current.newest,
    droppedThrough:
      isAnew && call >= current.droppedThrough && through !== undefined
        ? 0
        : current.droppedThrough,
    refusedReads: { ...NO_REFUSED_READS, link },
    hasGapWord: false,
    fullOn: undefined,
    reached: through !== undefined && through.seq > current.reached ? through.seq : current.reached,
    doubts: stillDoubted,
    isElsewhere: false,
    openAt: call > (current.openAt ?? call) ? undefined : current.openAt,
    ...namedWait({ ...current, waits: waitsStill(current.waits, store, sent) }, call, page, now),
  };
  const { broughtGaps, gaps, had, slept } = current;
  const after = slept.after !== undefined && call > slept.after ? undefined : slept.after;
  next = {
    ...next,
    broughtGaps: new Set([...broughtGaps, ...behind]),
    slept: { ...slept, after },
  };
  if (slept.from !== undefined && call > slept.from) {
    const isSaved =
      slept.isShown && [...slept.gaps].every(([name, word]) => word === "may" || gaps.has(name));
    const words = page.gaps
      .filter(isOwnLoss)
      .map(gapName)
      .filter((name) => !gaps.has(name) && !isToldByList(facts, name))
      .map((name) => [name, broughtGaps.has(name) || isSaved ? "may" : "has to"] as const);
    next = {
      ...next,
      slept: {
        ...slept,
        after,
        isShown: slept.isShown || isPastGaps(page, read),
        gaps: new Map([...words, ...slept.gaps]),
      },
    };
  }
  const isLower = isAnew && (had.store !== store || (through?.seq ?? 0n) < had.seq);
  if (call < had.since || call < had.last)
    return isLower ? { ...next, had: { ...had, store, seq: through?.seq ?? 0n } } : next;
  return {
    ...next,
    had: {
      ...had,
      last: call,
      ...(isAnew || had.store !== store || (through?.seq ?? 0n) > had.seq
        ? { store, seq: through?.seq ?? 0n }
        : {}),
    },
  };
}
