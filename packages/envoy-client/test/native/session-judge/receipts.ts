import { SESSION } from "./context";
import { holding } from "./dropped";
import type { Facts } from "./facts";
import { readingOf } from "./reading";

import type { SessionRequest } from "./types";

type ReceiptRequest = Extract<SessionRequest, { verb: "receipt" }>["request"];

const PAUSES_MS = [5_000, 10_000, 20_000, 30_000];

/** @internal How many answers in a row were lower than the place that their receipt named: when the last of those receipts
 * went, and when its answer came. The pause may count from either, and `most` also counts the tries without an answer. */
interface Low {
  readonly since: number;
  readonly at: number;
  readonly tries: number;
  readonly most: number;
}

/** @internal The highest place that went out for the present mailbox, and the lower answers to it. */
export interface Receipts {
  readonly sent: bigint;
  /** @internal How many answers in a row were lower than a place that went out, also to receipts that named none. */
  readonly lower: number;
  readonly low: Low | undefined;
}

export const NO_RECEIPTS: Receipts = { sent: 0n, lower: 0, low: undefined };

/** @internal The pause before the next try, without its random part. */
export const pauseOf = ({ tries }: { readonly tries: number }): number =>
  PAUSES_MS[Math.min(tries, PAUSES_MS.length) - 1] ?? 0;

/** @internal The last copy that the host has said is handled before the first unfinished one, as far as the reading goes. */
export function ownPlace(facts: Facts, through = readingOf(facts)?.seq ?? 0n): bigint {
  const { completed: handled } = facts;
  const copies = facts.copies.filter(({ store }) => store === facts.store);
  const refusing = [...facts.refusing.values()].filter(({ store }) => store === facts.store);
  const unfinished = [
    ...refusing.map(({ seq }) => seq),
    ...holding(facts).map(({ seq }) => seq),
    ...copies.flatMap(({ copy: { message_id, seq } }) =>
      handled.has(message_id) || facts.settled.has(message_id) ? [] : [seq]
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

/** @internal A place that no receipt has named goes at once, and one that an answer showed lower only after a pause. */
export function receiptDemands(facts: Facts, now: number): readonly string[] {
  const { sent, low } = facts.receipts;
  const own = ownPlace(facts);
  if (own <= facts.confirmedPlace) return [];
  if (own > sent) return ["receipts: a place that was never sent does not go at once"];
  return low !== undefined && now >= low.at + pauseOf({ tries: low.most }) * 1.25
    ? ["receipts: a place that an answer showed lower never goes again"]
    : [];
}

export function receiptSent(
  facts: Facts,
  { mailbox_id, places, handled, gaps }: ReceiptRequest,
  now: number
): { readonly receipts: Receipts; readonly faults: readonly string[] } {
  const { receipts } = facts;
  const { sent, low } = receipts;
  const place = places.get(SESSION)?.seq;
  if (mailbox_id !== facts.store || place === undefined) return { receipts, faults: [] };
  if (place > sent) return { receipts: { ...receipts, sent: place, low: undefined }, faults: [] };
  const isEarly =
    low !== undefined && handled === null && gaps.length === 0 && now < low.since + pauseOf(low);
  return {
    receipts,
    faults: isEarly
      ? ["receipts: a place that an answer showed lower goes again before its pause"]
      : [],
  };
}

export function receiptAnswered(
  { sent, low, lower }: Receipts,
  named: bigint | undefined,
  answered: bigint,
  { tries, ...times }: { readonly since: number; readonly at: number; readonly tries: number }
): Receipts {
  if (answered >= sent) return { sent, lower: 0, low: undefined };
  const isRepeated = named !== undefined && named > answered;
  return {
    sent,
    lower: lower + 1,
    low: isRepeated
      ? {
          ...times,
          tries: (low?.tries ?? 0) + 1,
          most: Math.max(low?.most ?? 0, tries, lower) + 1,
        }
      : low,
  };
}
