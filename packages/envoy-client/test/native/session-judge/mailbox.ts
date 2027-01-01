import { isReadingHeld } from "./dropped";
import { type Asked, type Facts, GIVEN_UP_MS, UNREAD } from "./facts";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { NONE } from "./nothing";
import { NO_RECEIPTS } from "./receipts";
import type { Moment } from "./removals";
import { endsWaits, waitsAt } from "./waits";

const heardOf = ({ heardBefore, highestHeard, reached, resetReach, store }: Facts): bigint =>
  [highestHeard, reached, resetReach].reduce(
    (highest, seq) => (seq > highest ? seq : highest),
    heardBefore.get(store) ?? 0n
  );

/** @internal No connection: a call from the mailbox before counts as one from before the connection. */
export const OTHER_MAILBOX = 0;

/** @internal The library goes on to this mailbox, and back to one that it has left only where a new page `leads` there. */
export function movesTo(facts: Facts, store: string, leads = false): Facts {
  if (facts.store === store || (!leads && facts.left.has(store))) return facts;
  return {
    ...facts,
    store,
    left: new Set([...facts.left, facts.store].filter((one) => one !== "" && one !== store)),
    pageThrough: undefined,
    liveThrough: undefined,
    page: undefined,
    movedAt: facts.store === "" ? facts.movedAt : facts.newest,
    storeFrom: facts.newest,
    resolveAfter: undefined,
    isElsewhere: false,
    pagedAt: 0,
    droppedThrough: 0,
    highestHeard: 0n,
    heardBefore: new Map(facts.heardBefore).set(facts.store, heardOf(facts)),
    copies: facts.copies.map((one) => ({ ...one, isPast: true })),
    resetReach: 0n,
    reached: 0n,
    confirmedPlace: 0n,
    receipts: NO_RECEIPTS,
    fullGaps: facts.store === "" ? facts.fullGaps : new Set(),
    had: NONE,
    leftOut: [],
    refusing: new Map([...facts.refusing].filter(([, one]) => one.store === store)),
    waits: waitsAt(facts.waits, store, facts.store !== ""),
    taken: new Map([...facts.taken].map(([id, one]) => [id, { ...one, link: OTHER_MAILBOX }])),
  };
}

/** @internal An answer that names another mailbox leads there, also one to an older try. To one that was left before only a page
 * leads back, so a read asks which one stands. */
export function namesStore(facts: Facts, store: string, sent: Moment): Facts {
  const next = endsWaits(facts, store, sent);
  return next.left.has(store) ? doubtedBy(next, store) : movesTo(next, store);
}

/** @internal A receipt for a mailbox that another one has replaced is refused again, so the next one may wait for the page that says which
 * one stands. */
export function leadsElsewhere(facts: Facts, store: string, { moment, request }: Asked): Facts {
  const next = namesStore(facts, store, moment);
  return {
    ...next,
    isElsewhere: next.isElsewhere || (request.verb === "receipt" && facts.left.has(store)),
  };
}

/** @internal A mailbox that was left is named again, so a read has to ask which one stands. */
export const doubtedBy = (facts: Facts, store: string): Facts => ({
  ...facts,
  doubts: new Map(facts.doubts).set(store, facts.newest),
});

/** @internal The library has gone on to another mailbox, and no page of it has come yet. */
export const isUnread = ({ left, pagedAt }: Pick<Facts, "left" | "pagedAt">): boolean =>
  left.size > 0 && pagedAt === 0;

/** @internal A number above every one that a confirmation has passed makes the receipt of its message owed again. */
export function takenAgain(
  { taken, highestById }: Pick<Facts, "taken" | "highestById">,
  id: string,
  { store, seq }: { readonly store: string; readonly seq: bigint }
): Facts["taken"] {
  const known = taken.get(id);
  const highest = highestById.get(id);
  const passed = highest?.store === store ? highest.seq : (known?.seq ?? 0n);
  if (known?.confirmed === undefined || known.store !== store || seq <= passed) return taken;
  const mayBeNew = known.confirmed === "over" ? { mayBeNew: true as const } : {};
  return new Map(taken).set(id, { store, seq, link: known.link, ...mayBeNew });
}

/** @internal What the host has called handled, without this message where it comes again after the library may have forgotten it. */
export const knownDone = (
  { completed, taken }: Pick<Facts, "completed" | "taken">,
  id: string
): ReadonlySet<string> =>
  taken.get(id)?.confirmed === "over"
    ? new Set([...completed].filter((other) => other !== id))
    : completed;

const isStartOwed = (facts: Facts, host: Host): boolean =>
  facts.pageThrough === undefined ||
  facts.droppedThrough > 0 ||
  facts.doubts.size > 0 ||
  facts.resolveAfter !== undefined ||
  isReadingHeld(facts, host);

/** @internal At a moment in which no read is out and none from the start is owed, each confirmed message may be forgotten. */
export function forgets(facts: Facts, { host, now }: Pick<Seen, "host" | "now">): Facts {
  const isOut = [...facts.open.values()].some(
    ({ at, id, request }) => id !== UNREAD && request.verb === "mail" && now - at < GIVEN_UP_MS
  );
  if (isOut || isStartOwed(facts, host)) return facts;
  const isOver = (id: string) => facts.taken.get(id)?.confirmed !== undefined;
  return {
    ...facts,
    taken: new Map(
      [...facts.taken].map(([id, one]) => [id, isOver(id) ? { ...one, confirmed: "over" } : one])
    ),
    dropped: new Map(
      [...facts.dropped].map(([name, one]) => [
        name,
        isOver(one.id) ? { ...one, isFinished: true } : one,
      ])
    ),
  };
}
