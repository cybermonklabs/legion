import type { Facts } from "./facts";
import { NONE } from "./nothing";
import { connectedRows } from "./overtaken";
import { begins, CONNECTION } from "./standstill";

/** @internal No call can go until the next connection, so no pause that ends before it is the only one that holds a list. */
export const disconnectedFacts = (facts: Facts, now: number): Facts => ({
  ...facts,
  isCut: true,
  stands: begins(facts.stands, CONNECTION, now),
  overtaken: { ...facts.overtaken, isFree: false },
});

/** @internal A new connection ends the calls of the one before, and its reading begins anew.
 * No place counts as sent on it yet. */
export function connectedFacts(facts: Facts, now: number): Facts {
  const { causes, copies, ending, link, overtaken, receipts, resetReach, stands, store } = facts;
  return {
    ...facts,
    ending: ending && { ...ending, isOut: ending.isOut || now >= ending.until },
    link: link + 1,
    isCut: false,
    overtaken: connectedRows(overtaken),
    hasRead: false,
    causes: causes + 1,
    had: NONE,
    receipts: { ...receipts, sent: 0n, low: undefined, lower: 0 },
    stands: begins(stands, CONNECTION, now),
    open: new Map(),
    beats: new Map(),
    trying: new Set(),
    pageThrough: undefined,
    receiptOwedAt: undefined,
    isElsewhere: false,
    liveThrough: undefined,
    page: undefined,
    claimed: undefined,
    droppedThrough: 0,
    resetReach: copies
      .filter((one) => one.store === store)
      .reduce((last, one) => (one.copy.seq > last ? one.copy.seq : last), resetReach),
  };
}
