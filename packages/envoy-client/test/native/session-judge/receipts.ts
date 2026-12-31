import { SESSION } from "./context";
import { holding, UNNAMED } from "./dropped";
import { type Facts, PUT_OFF_MS } from "./facts";
import { gapName } from "./host";
import { readingOf } from "./reading";

import type { SessionRequest } from "./types";

type ReceiptRequest = Extract<SessionRequest, { verb: "receipt" }>["request"];

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];

/** @internal How many answers in a row were lower than the place that their receipt named: when the last of those receipts
 * went, and when its answer came. The pause may count from either. `most` counts the tries without an answer too, since the pause may
 * grow with them. */
interface Low {
  readonly since: number;
  readonly at: number;
  readonly tries: number;
  readonly most: number;
}

/** @internal The highest place that went out for the present mailbox, and the lower answers to it. */
export interface Receipts {
  readonly sent: bigint;
  readonly low: Low | undefined;
  /** @internal All lower answers in a row on this connection, also those to a receipt that named no place. */
  readonly lower: number;
  /** @internal When the last of them came, and when its receipt went. */
  readonly lowerAt: number;
  readonly lowerSince: number;
  /** @internal When the pauses began anew. An answer to a receipt from before that may lengthen them, and need not. */
  readonly anewAt: number;
}

export const NO_RECEIPTS: Receipts = {
  sent: 0n,
  low: undefined,
  lower: 0,
  lowerAt: 0,
  lowerSince: 0,
  anewAt: 0,
};

/** @internal After a regular heartbeat a receipt that the service has called malformed goes again, and its pauses may begin anew. */
export const startsAnew = ({ low, ...receipts }: Receipts, now: number): Receipts => ({
  ...receipts,
  anewAt: now,
  low: low && { ...low, tries: 0 },
});

/** @internal The pause before the next try, without its random part. */
export const pauseOf = ({ tries }: { readonly tries: number }): number =>
  PAUSES_MS[Math.min(tries, PAUSES_MS.length) - 1] ?? 0;

/** @internal The last copy that the host has said is handled before the first unfinished one, as far as the reading goes. A refusal
 * without an answer holds the place at each number of its message, also while the wait of an earlier try keeps it from going out. A
 * word without a name holds its own number too: the copy there can be another message. */
export function ownPlace(facts: Facts, through = readingOf(facts)?.seq ?? 0n): bigint {
  const { completed: handled } = facts;
  const copies = facts.copies.filter(({ store }) => store === facts.store);
  const refusing = [...facts.refusing.values()].filter(({ store }) => store === facts.store);
  const isRefusing = (id: string) => refusing.some((one) => one.id === id);
  const waiting = [...facts.waits.values()].flatMap(({ target }) => {
    const known = target === undefined ? undefined : facts.taken.get(target);
    const isHeld = target !== undefined && !facts.settled.has(target);
    return isHeld && known?.store === facts.store ? [known.seq] : [];
  });
  const numbers = [...facts.taken].flatMap(([id, one]) =>
    one.store === facts.store && isRefusing(id) ? [one.seq] : []
  );
  const unfinished = [
    ...waiting,
    ...numbers,
    ...refusing.map(({ seq }) => seq),
    ...holding(facts).map(({ id, seq }) => (id === UNNAMED ? seq - 1n : seq)),
    ...copies.flatMap(({ copy: { message_id, seq } }) =>
      (handled.has(message_id) && !isRefusing(message_id)) || facts.settled.has(message_id)
        ? []
        : [seq]
    ),
  ];
  return copies.reduce(
    (last, { copy: { message_id, seq } }) =>
      seq > last &&
      seq <= through &&
      handled.has(message_id) &&
      !unfinished.some((open) => open < seq)
        ? seq
        : last,
    0n
  );
}

/** @internal The place that a receipt has to name. The page of a read from the start sets the number of the library anew, also
 * below a live copy, and no receipt goes beyond that number. It stays so where no read has to name a number any more. An older page
 * counts once the host has a copy of it. */
export function duePlace(facts: Facts): bigint {
  const { copies, had, store } = facts;
  const ends =
    had.store === store
      ? [had.seq]
      : copies.flatMap((one) => (one.isBefore && one.store === store ? [one.copy.seq - 1n] : []));
  const through = readingOf(facts)?.seq ?? 0n;
  return ownPlace(
    facts,
    ends.reduce((least, end) => (end < least ? end : least), through)
  );
}

/** @internal The library may keep a put-off copy that a page from the start leaves out until its five seconds are over. It holds
 * the place as long. */
function leastPlace(facts: Facts, now: number): bigint {
  const own = duePlace(facts);
  return facts.leftOut.reduce(
    (least, { at, id, seq }) =>
      now <= at + PUT_OFF_MS && !facts.completed.has(id) && seq <= least ? seq - 1n : least,
    own
  );
}

/** @internal A place that no receipt has named goes at once, and one that an answer showed lower only after a pause. */
export function receiptDemands(facts: Facts, now: number): readonly string[] {
  const { sent, low } = facts.receipts;
  const own = leastPlace(facts, now);
  if (own <= facts.confirmedPlace) return [];
  if (own > sent) return ["receipts: a place that was never sent does not go at once"];
  return low !== undefined && now >= low.at + pauseOf({ tries: low.most }) * 1.25
    ? ["receipts: a place that an answer showed lower never goes again"]
    : [];
}

/** @internal A gap that a receipt has named waits after a lower answer until the next try can go at the latest. */
export const mayGapsWait = ({ receipts }: Facts, now: number): boolean => {
  const { low, lower, lowerAt } = receipts;
  const tries = Math.max(low?.most ?? 0, lower);
  return tries > 0 && now < lowerAt + pauseOf({ tries }) * 1.25;
};

/** @internal Each receipt names the place that is owed, also one for a gap alone. One at or below the answered place may be left out. */
const isLeftOut = (facts: Facts, now: number, place = 0n): boolean => {
  const own = facts.pageThrough === undefined ? 0n : leastPlace(facts, now);
  return own > facts.confirmedPlace && own > place;
};

export function receiptSent(
  facts: Facts,
  { mailbox_id, places, handled, gaps }: ReceiptRequest,
  now: number
): { readonly receipts: Receipts; readonly faults: readonly string[] } {
  const { receipts } = facts;
  const { anewAt, sent, low, lower, lowerSince } = receipts;
  const place = places.get(SESSION)?.seq;
  if (mailbox_id !== facts.store) return { receipts, faults: [] };
  if (isLeftOut(facts, now, place))
    return { receipts, faults: ["receipts: a receipt leaves out a finished place"] };
  if (place !== undefined && place > sent)
    return { receipts: { ...receipts, sent: place, low: undefined }, faults: [] };
  const isRepeat = handled === null && gaps.every((gap) => facts.namedGaps.has(gapName(gap)));
  if (isRepeat && place !== undefined && low !== undefined && now < low.since + pauseOf(low))
    return {
      receipts,
      faults: ["receipts: a place that an answer showed lower goes again before its pause"],
    };
  const isInFirstPause =
    lower > 0 && lowerSince >= anewAt && now < lowerSince + pauseOf({ tries: 1 });
  return {
    receipts,
    faults:
      isRepeat && gaps.length > 0 && isInFirstPause
        ? ["receipts: a gap that a receipt has named goes again before its pause"]
        : [],
  };
}

export function receiptAnswered(
  { anewAt, sent, low, lower }: Receipts,
  named: bigint | undefined,
  answered: bigint,
  { most, ...times }: { readonly since: number; readonly at: number; readonly most: number }
): Receipts {
  if (answered >= sent) return { ...NO_RECEIPTS, sent, anewAt };
  const isRepeated = named !== undefined && named > answered;
  return {
    sent,
    anewAt,
    lower: lower + 1,
    lowerAt: times.at,
    lowerSince: times.since,
    low: isRepeated
      ? {
          ...times,
          tries: (low?.tries ?? 0) + Number(times.since >= anewAt),
          most: Math.max(low?.most ?? 0, most, lower) + 1,
        }
      : low,
  };
}
