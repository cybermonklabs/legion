import { type Facts, NONE } from "./facts";
import { begins, CONNECTION } from "./standstill";

/** @internal A new connection ends the calls of the one before, and its reading begins anew. */
export function connectedFacts(facts: Facts, now: number): Facts {
  const { causes, copies, ending, link, receipts, resetReach, stands, store } = facts;
  return {
    ...facts,
    ending: ending && { ...ending, isOut: ending.isOut || now >= ending.until },
    link: link + 1,
    causes: causes + 1,
    had: NONE,
    receipts: { ...receipts, lower: 0, low: undefined },
    stands: begins(stands, CONNECTION, now),
    open: new Map(),
    beats: new Map(),
    trying: new Set(),
    pageThrough: undefined,
    liveThrough: undefined,
    page: undefined,
    droppedThrough: 0,
    resetReach: copies
      .filter((one) => one.store === store)
      .reduce((last, one) => (one.copy.seq > last ? one.copy.seq : last), resetReach),
  };
}
