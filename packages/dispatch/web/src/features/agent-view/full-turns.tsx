import { useAuiState } from "@assistant-ui/react";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import { FIRST_CARDS, isKeptNear, useCardNear } from "../../lib/near-cards";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import {
  holdsTheReader,
  letTheLineGo,
  NearTurns,
  TurnHoldsTheLine,
  useLineHold,
} from "./reasoning-body";
import { TurnRoot } from "./turn-frames";

/**
 * Which turns of the live view are drawn in full. A turn that has not yet come near the reader
 * draws in its held form (`HeldTurn`); one that comes near is drawn in full and stays full, so
 * the page keeps every loaded turn and the browser's find reaches every word of it.
 *
 * A turn is near once the near watch says so (`useCardNear`), or while it is one of the newest
 * screenful the band has not let go (`FIRST_CARDS`), while the session still writes it, or where
 * the browser reports no intersections (`isKeptNear`). The thread keeps the turns it drew in full
 * (`TurnsDrawnFull`), so neither the band's release nor a new element for the turn draws one held
 * again: its reasoning parts follow the band by themselves, and a part the reader folded stays
 * folded.
 *
 * A held turn takes a hold on the reader's line as the near watch reports it near, and swaps to
 * its full form under it (`useSwapWhenNear`); the hold passes to the thread, and the full form
 * keeps it until its bodies have formatted, with no `data-markdown-pending` left in it, until the
 * turn goes far, or until it leaves the page (`FullTurn`). Its bodies keep no place of their own
 * meanwhile (`TurnHoldsTheLine`). A turn that comes near while the reader's own scroll may still
 * be moving the page stays held until that scroll ends, since the follow hook writes nothing
 * meanwhile and a full form swapped in then would move the reader's line; and one that holds the
 * keyboard's focus or an end of the selection, as a find's match does, stays held until the
 * reader leaves it.
 */

/** The hold on the reader's line a swap handed over, and whether a full form keeps it now. */
interface Swap {
  readonly release: () => void;
  claimed: boolean;
}

/** The turns a thread draws in full for good, by key. */
export interface TurnsDrawn {
  /** Whether the turn `turn` is drawn in full. */
  full(turn: string): boolean;
  /** Counts the turn `turn` drawn in full as it already is, telling no one. */
  keep(turn: string): void;
  /** Draws the turn `turn` in full in place of its held form, the hold on the reader's line
   *  `release` lets go of, where the swap took one, kept for its full form. */
  swap(turn: string, release: (() => void) | undefined): void;
  /** Whether a hold the swap of the turn `turn` handed over is still out. */
  holding(turn: string): boolean;
  /** The full form of the turn `turn` keeps its swap's hold. */
  claim(turn: string): void;
  /** The full form of the turn `turn` left the page: its swap's hold goes a task later unless a
   *  full form claims it again, as one drawn again from a new element does. */
  unclaim(turn: string): void;
  /** Lets the hold of the turn `turn`'s swap go. */
  letGo(turn: string): void;
  /** Tells `listener` when the turn `turn` is swapped in full, until the function it answers is
   *  called. */
  subscribe(turn: string, listener: () => void): () => void;
}

/** A store of the turns drawn in full, for the life of one thread. */
export function turnsDrawn(): TurnsDrawn {
  const full = new Set<string>();
  const swaps = new Map<string, Swap>();
  const listeners = keyedListeners();
  // A swap whose full form never claims it, or leaves the page, lets its hold go: one task is
  // time for the commit that draws the full form, and for a full form drawn again.
  const unclaimedGoes = (turn: string) => {
    setTimeout(() => {
      const swap = swaps.get(turn);
      if (swap === undefined || swap.claimed) return;
      swaps.delete(turn);
      swap.release();
    }, 0);
  };
  return {
    claim: (turn) => {
      const swap = swaps.get(turn);
      if (swap !== undefined) swap.claimed = true;
    },
    full: (turn) => full.has(turn),
    holding: (turn) => swaps.has(turn),
    keep: (turn) => {
      full.add(turn);
    },
    letGo: (turn) => {
      const swap = swaps.get(turn);
      if (swap === undefined) return;
      swaps.delete(turn);
      letTheLineGo(swap.release);
    },
    subscribe: listeners.subscribe,
    swap: (turn, release) => {
      if (full.has(turn)) {
        release?.();
        return;
      }
      full.add(turn);
      if (release !== undefined) swaps.set(turn, { claimed: false, release });
      listeners.tell(turn);
      unclaimedGoes(turn);
    },
    unclaim: (turn) => {
      const swap = swaps.get(turn);
      if (swap === undefined) return;
      swap.claimed = false;
      unclaimedGoes(turn);
    },
  };
}

/** Outside a thread every turn is drawn in full. */
const EVERY_TURN_FULL: TurnsDrawn = {
  claim: () => {},
  full: () => true,
  holding: () => false,
  keep: () => {},
  letGo: () => {},
  subscribe: () => () => {},
  swap: () => {},
  unclaim: () => {},
};

export const TurnsDrawnFull = createContext<TurnsDrawn>(EVERY_TURN_FULL);

/** Whether the turn `turn` is drawn in full: once it was, while the session still writes it, or
 *  while it counts as near with no report, one of the newest screenful no band let go
 *  included. */
export function useTurnDrawnFull(turn: string): boolean {
  const drawn = useContext(TurnsDrawnFull);
  const turns = useContext(NearTurns);
  const kept = useAuiState((state) =>
    state.message.status?.type === "running"
      ? "written"
      : state.thread.messages.length - state.message.index <= FIRST_CARDS
        ? "newest"
        : undefined
  );
  const subscribe = useCallback(
    (listener: () => void) => drawn.subscribe(turn, listener),
    [drawn, turn]
  );
  const swapped = useSyncExternalStore(subscribe, () => drawn.full(turn));
  const full = swapped || kept === "written" || isKeptNear(turns, turn, kept === "newest");
  useLayoutEffect(() => {
    if (full) drawn.keep(turn);
  }, [drawn, full, turn]);
  return full;
}

/** A turn's full form, `children`: under the hold its swap from the held form handed over, until
 *  its bodies have formatted, it goes far, or it leaves the page. Its frame is the element
 *  watched (`TurnRoot`). */
export function FullTurn({ children, turn }: { children: ReactNode; turn: string }): ReactNode {
  const drawn = useContext(TurnsDrawnFull);
  const turns = useContext(NearTurns);
  const root = useRef<HTMLDivElement>(null);
  const [holds, setHolds] = useState(() => drawn.holding(turn));
  const letGo = useCallback(() => {
    drawn.letGo(turn);
    setHolds(false);
  }, [drawn, turn]);
  useCardNear(turns, turn, false, undefined, letGo);
  useLayoutEffect(() => {
    if (!drawn.holding(turn)) {
      setHolds(false);
      return;
    }
    const element = root.current;
    if (element === null) throw new Error(`the full form of the turn ${turn} drew no frame`);
    drawn.claim(turn);
    let watching = true;
    const formatted = () => {
      if (!watching || element.querySelector("[data-markdown-pending]") !== null) return;
      watching = false;
      watch.disconnect();
      letGo();
    };
    const watch = new MutationObserver(formatted);
    watch.observe(element, {
      attributeFilter: ["data-markdown-pending"],
      childList: true,
      subtree: true,
    });
    // A body the parse worker takes marks itself pending in the commit after this one.
    queueMicrotask(formatted);
    return () => {
      watching = false;
      watch.disconnect();
      drawn.unclaim(turn);
    };
  }, [drawn, letGo, turn]);
  return (
    <TurnRoot.Provider value={root}>
      <TurnHoldsTheLine.Provider value={holds}>{children}</TurnHoldsTheLine.Provider>
    </TurnRoot.Provider>
  );
}

/** Watches the held turn `turn`, whose element is `root`, and swaps it to its full form once it
 *  comes near, under a hold on the reader's line taken as it comes near, once the reader's scroll
 *  has ended and the reader is not in it. */
export function useSwapWhenNear(turn: string, root: RefObject<HTMLElement | null>): void {
  const turns = useContext(NearTurns);
  const drawn = useContext(TurnsDrawnFull);
  const hold = useLineHold("swap");
  const near = useCardNear(turns, turn, false, hold.take, hold.letGo);
  const [readerIn, setReaderIn] = useState(false);
  useLayoutEffect(() => {
    if (!near || readerIn) return;
    const element = root.current;
    if (element !== null && holdsTheReader(element)) {
      hold.letGo();
      setReaderIn(true);
      return;
    }
    // A turn near as it mounts came near with no report to take the hold in.
    hold.take();
    const swap = () => drawn.swap(turn, hold.handOver());
    if (!theReaderIsScrolling()) {
      swap();
      return;
    }
    return watchTheReadersScroll(swap);
  }, [drawn, hold, near, readerIn, root, turn]);
  useEffect(() => {
    if (!readerIn) return;
    // A focus move fires `focusout` before the focus lands and a selection is read once it is
    // made, so each is checked a task later.
    let check: ReturnType<typeof setTimeout> | undefined;
    const left = () => {
      clearTimeout(check);
      check = setTimeout(() => {
        const element = root.current;
        if (element === null || !holdsTheReader(element)) setReaderIn(false);
      });
    };
    const moves = ["focusin", "focusout", "selectionchange"] as const;
    for (const move of moves) document.addEventListener(move, left);
    return () => {
      clearTimeout(check);
      for (const move of moves) document.removeEventListener(move, left);
    };
  }, [readerIn, root]);
}
