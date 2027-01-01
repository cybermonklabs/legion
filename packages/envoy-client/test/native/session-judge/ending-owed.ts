import { SESSION } from "./context";
import { holding } from "./dropped";
import { elsewhereUntil, LONGEST_PART, noListUntil } from "./elsewhere";
import { type Asked, type Facts, UNANSWERED_MS, UNREAD } from "./facts";
import { gapName, type Host } from "./host";
import { mayWait } from "./overtaken";
import { readingOf } from "./reading";
import { duePlace, pauseOf } from "./receipts";
import { needsStart, startOwed } from "./restoration";
import { callKey } from "./types";
import { longestUntil, surelyWaits, waitsFor, waitsOfCall, waitUntil } from "./waits";

/** @internal What is left so late goes out at once, and the end with it. */
export const LAST_CALLS_MS = 2_000;
const LAST_ANSWER_MS = 1_000;
const LEAST_PAUSE_MS = 250;

function lastTryAt({ ending, sent }: Facts, key: string): number | undefined {
  if (ending === undefined || ending.isOut) return undefined;
  const at = ending.until - LAST_CALLS_MS - LAST_ANSWER_MS;
  return (sent.get(key)?.at ?? 0) < at ? at : undefined;
}

const unreadAt = ({ open }: Facts, key: string): readonly number[] =>
  [...open.values()]
    .filter(({ id, request }) => id === UNREAD && callKey(request) === key)
    .map(({ at }) => at);

/** @internal */
export function isLastTry(facts: Facts, key: string, now: number): boolean {
  const at = lastTryAt(facts, key);
  const last = Math.max(-Infinity, ...unreadAt(facts, key));
  return at !== undefined && now >= Math.max(at, last + LEAST_PAUSE_MS);
}

/** @internal The receipts and refusals that are out. The places in the answer to a newer receipt settle the older ones, and any answer that
 * a message is refused settles each refusal of it. */
export const unsettled = ({ answeredCalls, open, refusing }: Facts) =>
  [...open].filter(
    ([call, { id, request }]) =>
      id !== UNREAD &&
      (request.verb === "refuse"
        ? refusing.has(callKey(request))
        : request.verb === "receipt" && call > (answeredCalls.get(callKey(request)) ?? 0))
  );

/** @internal A refusal is out again that an older try has settled. The library may have taken that answer for a lost one. */
export const isAskedAgain = ({ answeredCalls, open }: Facts): boolean =>
  [...open].some(
    ([call, { id, request }]) =>
      id !== UNREAD &&
      request.verb === "refuse" &&
      call > (answeredCalls.get(callKey(request)) ?? 0)
  );

function unreadUntil(facts: Facts, key: string) {
  const at = unreadAt(facts, key);
  const least = Math.max(0, ...at.map((one) => one + UNANSWERED_MS));
  const last = Math.max(
    lastTryAt(facts, key) ?? Infinity,
    ...at.map((one) => one + LEAST_PAUSE_MS)
  );
  return {
    least: Math.min(least, last),
    most: Math.max(0, ...at.map((one) => one + pauseOf({ tries: Infinity }) * LONGEST_PART)),
  };
}

/** @internal When a receipt or a refusal can go at the earliest and has to go at the latest: after the wait that the service has named
 * for it, for a refusal also under another mailbox, after its pause where such a call has heard of another mailbox, and after that of
 * an answer without use, which the next regular heartbeat ends where the service has called the call malformed. */
export function heldUntil(facts: Facts, kind: "receipt" | "refuse", key: string) {
  const waits = waitsOfCall(facts, key, facts.refusing.get(key)?.id);
  const pause = elsewhereUntil(facts, kind, facts.store);
  const unread = unreadUntil(facts, key);
  return {
    least: Math.max(pause.least, facts.bad.has(key) ? 0 : unread.least, ...waits.map(waitUntil)),
    most: Math.max(
      pause.most,
      unread.most,
      ...[...waits, ...waitsFor(facts, key)].map(longestUntil)
    ),
  };
}

const refusalsLeft = (
  facts: Facts,
  isInTime: (key: string, one: { readonly id: string | undefined; readonly seq: bigint }) => boolean
): boolean =>
  [...facts.refusing].some(([key, one]) => one.store === facts.store && isInTime(key, one));

/** @internal A live copy has shown the message since the last page. The host is given no copy that the library refuses itself. */
export const isShownLive = ({ copies, had, heard }: Facts, id: string, seq: bigint): boolean =>
  (heard.get(id)?.after ?? 0) >= had.since &&
  !copies.some((one) => one.isBefore && one.copy.message_id === id && one.copy.seq === seq);

function isNextPageFree({ completed, gaps, page, settled }: Facts, host: Host): boolean {
  if (page?.page.more !== true) return false;
  const isOpen = (id: string) => host.open.some(({ name }) => name === id);
  return (
    page.page.copies.every(
      ({ message_id: id }) =>
        completed.has(id) || settled.has(id) || host.refused.has(id) || isOpen(id)
    ) && page.page.gaps.map(gapName).every((name) => gaps.has(name) || isOpen(name))
  );
}

function confirms(facts: Facts, { request, shown }: Asked): boolean {
  if (request.verb !== "receipt") return true;
  const { gaps, handled, places } = request.request;
  const place = places.get(SESSION)?.seq ?? 0n;
  const counts = shown !== undefined && shown < place ? shown : place;
  const isNews = request.request.mailbox_id !== facts.store || counts > facts.confirmedPlace;
  return (
    (handled !== null && !facts.namedDone.has(handled.message_id)) ||
    gaps.some((gap) => facts.gaps.get(gapName(gap)) === false) ||
    (isNews &&
      [...facts.taken].some(
        ([id, { confirmed, seq, store }]) =>
          store === request.request.mailbox_id &&
          confirmed === undefined &&
          seq <= counts &&
          facts.completed.has(id)
      ))
  );
}

/** @internal Whether a receipt or a refusal for the present mailbox is out that says something new, or a receipt is owed that this
 * connection can still take: for the place once its first page has come, and before that for any message that no answered place
 * has passed. What a pause can hold beyond the bound may be left, also the list and the page that another connection needs first, and what went out before the
 * mailbox was the present one again. */
export function hasReceiptLeft(facts: Facts, host: Host, until: number): boolean {
  const { confirmedPlace, pageThrough, store } = facts;
  const { low, lower, lowerAt, sent } = facts.receipts;
  const isHeld = (key: "list" | "mail") =>
    facts.bad.has(key) || waitsFor(facts, key).some((one) => longestUntil(one) >= until);
  const isListHeld = startOwed(facts) && (isHeld("list") || mayWait(facts, until));
  const isAnew = facts.isCut || facts.storedList?.rights !== facts.rights;
  if (isAnew && (isListHeld || isHeld("mail"))) return false;
  const isReadHeld =
    isHeld("mail") || unreadUntil(facts, "mail").most >= until || noListUntil(facts) >= until;
  const canGoOn = !isReadHeld && !startOwed(facts) && isNextPageFree(facts, host);
  const isOut = unsettled(facts).some(([call, asked]) => {
    const { request } = asked.request;
    const isOwn = "mailbox_id" in request && request.mailbox_id === store;
    return isOwn && !facts.isCut && call > facts.storeFrom && confirms(facts, asked);
  });
  if (isOut) return true;
  if (
    pageThrough !== undefined &&
    refusalsLeft(
      facts,
      (key, { id, seq }) =>
        !facts.bad.has(key) &&
        (canGoOn ||
          (seq <= (readingOf(facts)?.seq ?? 0n) && seq <= facts.had.seq) ||
          (id !== undefined && isShownLive(facts, id, seq))) &&
        heldUntil(facts, "refuse", key).most < until
    )
  )
    return true;
  if (facts.bad.has("receipt") || heldUntil(facts, "receipt", "receipt").most >= until)
    return false;
  if (pageThrough === undefined && isReadHeld) return false;
  const pause = { at: low?.at ?? lowerAt, tries: Math.max(low?.most ?? 0, lower) };
  const isTooLate = pause.at + pauseOf(pause) * LONGEST_PART >= until;
  if (pageThrough !== undefined)
    return duePlace(facts) > (isTooLate && sent > confirmedPlace ? sent : confirmedPlace);
  return !startOwed(facts) && hasUnconfirmed(facts);
}

/** @internal A list for the present rights is out, and nothing but its `stored` is missing for the first page of the connection. */
export const isListForRightsOut = (facts: Facts, heard = 0): boolean =>
  facts.pageThrough === undefined &&
  facts.storedList?.rights !== facts.rights &&
  !needsStart(facts) &&
  [...facts.open].some(
    ([call, { id, request, rights }]) =>
      call > heard && id !== UNREAD && request.verb === "list" && rights === facts.rights
  );

/** @internal The host has handled a message that no receipt has confirmed. */
export const hasUnconfirmed = ({ completed, taken }: Facts): boolean =>
  [...taken].some(([id, { confirmed }]) => confirmed === undefined && completed.has(id));

function isNamed({ completed, namedDone, taken }: Facts): boolean {
  const last = new Map<string, readonly [string, bigint]>();
  for (const [id, { seq, store }] of taken)
    if (completed.has(id) && seq > (last.get(store)?.[1] ?? -1n)) last.set(store, [id, seq]);
  return [...last.values()].every(([id]) => namedDone.has(id));
}

const isNumberAway = ({ completed, confirmedPlace, shownAway, store: present }: Facts): boolean =>
  [...shownAway].some(
    ([id, { seq, store }]) => store === present && seq > confirmedPlace && completed.has(id)
  );

function isPlaceUnsaid(facts: Facts): boolean {
  const { confirmedPlace, pageThrough, putOff, receipts } = facts;
  if (pageThrough === undefined) return false;
  const isWhole = putOff.size === 0 && holding(facts).length === 0;
  const place = isWhole ? pageThrough.seq : duePlace(facts);
  return place > confirmedPlace && place > receipts.sent;
}

/** @internal An empty page brings a receipt too, though it moves no place. */
const isEmptyPageUnsaid = ({ pagedAt, reached, receipts }: Facts): boolean =>
  pagedAt > 0 && reached === 0n && !receipts.isAnswered;

/** @internal Whether a receipt or a refusal is owed that can go: only the first page of the connection holds them, and while a
 * sign-in is owed none comes, unless the program only stops: then its lists still go. The list for new rights may be out already. One that waits can go only if its pause ends
 * within the bound. What a receipt said that has heard of another mailbox, or had an answer of no use, is still to be said. */
export function owesReceipt(facts: Facts, host: Host, until: number): boolean {
  const { confirmedPlace, copies, gaps, pageThrough, store, taken } = facts;
  const { low, sent } = facts.receipts;
  if (
    pageThrough === undefined &&
    startOwed(facts) &&
    !facts.ending?.isStop &&
    !isListForRightsOut(facts)
  )
    return false;
  const isReadOut = [...facts.open.values()].some(
    ({ id, request }) => id !== UNREAD && request.verb === "mail"
  );
  const isHeld = !isReadOut && surelyWaits(facts).some((one) => waitUntil(one) >= until);
  if (pageThrough === undefined && isHeld) return false;
  if (pageThrough === undefined && facts.putOff.size === 0 && facts.reached > confirmedPlace)
    return true;
  const isBack =
    pageThrough === undefined &&
    copies.some((one) => one.store !== store && host.handled.has(one.copy.message_id));
  const page = facts.page?.page;
  const isRefusalAhead =
    (page?.more === true || page?.retry_after_ms !== undefined) &&
    [...taken].some(
      ([id, one]) => one.store === store && host.refused.has(id) && !facts.settled.has(id)
    );
  if (isBack || isRefusalAhead) return true;
  const isUnheard = [...facts.open.values()].some(
    ({ id, request }) =>
      id === UNREAD && request.verb === "receipt" && request.request.mailbox_id === store
  );
  const { least } = elsewhereUntil(facts, "refuse", store);
  if (
    refusalsLeft(facts, (key) => heldUntil(facts, "refuse", key).least < until) ||
    (least > 0 && least < until && host.refused.size > 0)
  )
    return true;
  if (heldUntil(facts, "receipt", "receipt").least >= until) return false;
  if (isPlaceUnsaid(facts) || (pageThrough === undefined && isNumberAway(facts))) return true;
  if (isUnheard || elsewhereUntil(facts, "receipt", store).least > 0) return true;
  if (isEmptyPageUnsaid(facts)) return true;
  const isPauseLong = low !== undefined && low.since + pauseOf(low) >= until;
  const isOwed = ([name, isOver]: readonly [string, boolean]) =>
    !isOver && !(isPauseLong && facts.namedGaps.has(name));
  if ([...gaps].some(isOwed) || !isNamed(facts)) return true;
  if (facts.bad.has("receipt")) return true;
  if (low !== undefined && duePlace(facts) <= sent) return !isPauseLong;
  return (
    sent > confirmedPlace ||
    [...taken.values()].some(({ confirmed }) => confirmed === undefined) ||
    copies.some(
      ({ store: other, copy }) =>
        other === store && copy.seq > confirmedPlace && host.handled.has(copy.message_id)
    )
  );
}
