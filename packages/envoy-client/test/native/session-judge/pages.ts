import type { SessionMailPage, SessionReceiptRequest } from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import { goneOver, type ObservedCopy, shownIn } from "./dropped";
import type { Asked, Facts } from "./facts";
import { gapName, type Host, withOne } from "./host";
import { knownDone, movesTo, OTHER_MAILBOX, takenAgain } from "./mailbox";
import { crossesGaps } from "./page-gaps";
import { lowerPlace, toldSpots } from "./page-place";
import { receiptAnswered } from "./receipts";
import type { SessionRequest } from "./types";
import { waitsAt, withPage } from "./waits";

type MailRequest = Extract<SessionRequest, { verb: "mail" }>["request"];

/** @internal A page from the service's own place passes over what it no longer shows, but for what the host has open. */
function passesOver(facts: Facts, page: SessionMailPage, { open }: Host): Facts {
  const through = page.through.get(SESSION)?.seq ?? 0n;
  const shown = new Set(page.copies.map(({ seq }) => seq));
  const shownIds = new Set(page.copies.map(({ message_id }) => message_id));
  const isPassed = (id: string, store: string | undefined, seq: bigint) =>
    store === page.mailbox_id && seq <= through && !open.some(({ name }) => name === id);
  return {
    ...facts,
    copies: facts.copies.filter(
      ({ store, copy }) => shown.has(copy.seq) || !isPassed(copy.message_id, store, copy.seq)
    ),
    putOff: new Map(
      [...facts.putOff].filter(([id]) => {
        const heard = facts.heard.get(id);
        return shownIds.has(id) || !isPassed(id, heard?.store, heard?.seq ?? 0n);
      })
    ),
  };
}

/** @internal The wait of a page counts also where the page gives nothing. It belongs to the mailbox that the page
 * names, also while none is known. */
export function namedWait(
  { namedWaits, waits }: Facts,
  call: number,
  { mailbox_id, retry_after_ms: ms }: SessionMailPage,
  now: number
): Pick<Facts, "namedWaits" | "waits"> {
  if (ms === undefined) return { namedWaits, waits };
  const nth = namedWaits + 1;
  return {
    namedWaits: nth,
    waits: withPage(waits, mailbox_id, { call, at: now, ms, nth }),
  };
}

const wordsOf = ({ copies, mailbox_id: store }: SessionMailPage) =>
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
  page: SessionMailPage,
  { after, mailbox_id: named }: MailRequest,
  now: number
): Facts {
  if (page.mailbox_id !== facts.store)
    return {
      ...facts,
      dropped: shownIn(facts, wordsOf(page)),
      openAt: named === undefined && !after.has(SESSION) ? facts.newest : facts.openAt,
    };
  const crossed = crossesGaps(facts, call, page);
  return droppedFacts(after.has(SESSION) ? crossed : lowerPlace(crossed, page), call, page, now);
}

export function pageFacts(
  facts: Facts,
  call: number,
  page: SessionMailPage,
  {
    now,
    host,
    read,
  }: {
    readonly now: number;
    readonly host: Host;
    readonly read: MailRequest;
  }
): Facts {
  const isAnew = !read.after.has(SESSION);
  const { doubts, movedAt } = facts;
  const isPassedOver =
    call <= movedAt || (call <= facts.invalidatedThrough && page.mailbox_id !== facts.store);
  const isOpen = doubts.size === 0 ? facts.pageThrough === undefined : call > facts.pagedAt;
  const leads = isAnew && read.mailbox_id === undefined && isOpen && call > movedAt;
  const crossed = crossesGaps(facts, call, page);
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
  const isOtherTry =
    page.mailbox_id === facts.store && facts.pageThrough !== undefined && call <= facts.pagedAt;
  const isBeforeReset = call < facts.droppedThrough;
  if (isPassedOver || call <= facts.invalidatedThrough || isOtherTry || isBeforeReset)
    return droppedFacts(lowered, call, page, now);
  const moved = movesTo(lowered, page.mailbox_id, leads);
  const storeFrom = moved.store === lowered.store ? lowered.storeFrom : call;
  const current = isAnew ? passesOver(moved, page, host) : moved;
  const { link, rights } = current;
  const heard = new Map(current.heard);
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
      taken.set(id, { ...known, store, seq, link: OTHER_MAILBOX });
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
    pagedAt: current.newest,
    droppedThrough:
      isAnew && call >= current.droppedThrough && through !== undefined
        ? 0
        : current.droppedThrough,
    refusedReads: { tries: 0, at: 0, link },
    hasGapWord: false,
    reached: through !== undefined && through.seq > current.reached ? through.seq : current.reached,
    doubts: stillDoubted,
    isElsewhere: false,
    openAt: call > (current.openAt ?? call) ? undefined : current.openAt,
    ...namedWait({ ...current, waits: waitsAt(current.waits, "") }, call, page, now),
  };
  const { broughtGaps, gaps, had, slept } = current;
  next = { ...next, broughtGaps: new Set([...broughtGaps, ...behind]) };
  if (slept.from !== undefined && call > slept.from) {
    const words = behind
      .filter((name) => !gaps.has(name))
      .map((name) => [name, broughtGaps.has(name) ? "may" : "has to"] as const);
    const isFirst = slept.after !== undefined && call > slept.after;
    next = {
      ...next,
      slept: {
        ...slept,
        after: isFirst ? undefined : slept.after,
        isShown: true,
        gaps: new Map([...words, ...slept.gaps]),
      },
    };
  }
  if (call < had.since || call < had.last) return next;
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

export function confirmedFacts(
  facts: Facts,
  store: string,
  place: bigint,
  { gaps, handled, places }: Pick<SessionReceiptRequest, "gaps" | "handled" | "places">,
  reads: readonly number[],
  times: { readonly since: number; readonly at: number; readonly most: number },
  { again, shown }: Pick<Asked, "again" | "shown">
): Facts {
  const settled = shown !== undefined && shown < place ? shown : place;
  const taken = new Map(facts.taken);
  for (const [id, known] of taken) {
    const highest = facts.highestById.get(id);
    if (
      known.confirmed !== undefined ||
      known.store !== store ||
      (highest?.store === store ? highest.seq : known.seq) > settled
    )
      continue;
    taken.set(id, { ...known, confirmed: "known" });
  }
  const saved = new Map(facts.gaps);
  const confirmed = new Set(gaps.map(gapName).filter((name) => !again.has(name)));
  for (const name of confirmed) if (saved.has(name)) saved.set(name, true);
  return {
    ...facts,
    taken,
    namedDone: handled === null ? facts.namedDone : withOne(facts.namedDone, handled.message_id),
    ...(store === facts.store
      ? {
          confirmedPlace: settled,
          receipts: receiptAnswered(facts.receipts, places.get(SESSION)?.seq, place, times),
        }
      : {}),
    gaps: saved,
    broughtGaps: new Set([...facts.broughtGaps].filter((name) => !confirmed.has(name))),
    copies: facts.copies.filter(
      (one) =>
        one.store !== store ||
        one.copy.seq > settled ||
        !(facts.completed.has(one.copy.message_id) || facts.settled.has(one.copy.message_id)) ||
        reads.some((call) => one.call !== undefined && call <= one.call)
    ),
  };
}
