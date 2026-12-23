import { useAuiState } from "@assistant-ui/react";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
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
  ReasoningThread,
  TurnHoldsTheLine,
  useLineHold,
  useReaderLeaves,
} from "./reasoning-body";
import { TurnRoot } from "./turn-frames";

interface Swap {
  readonly release: () => void;
  claimed: boolean;
}

export interface TurnsDrawn {
  full(turn: string): boolean;
  keep(turn: string): void;
  swap(turn: string, release: (() => void) | undefined): void;
  holding(turn: string): boolean;
  claim(turn: string): void;
  unclaim(turn: string): void;
  letGo(turn: string): void;
  subscribe(turn: string, listener: () => void): () => void;
}

export function turnsDrawn(): TurnsDrawn {
  const full = new Set<string>();
  const swaps = new Map<string, Swap>();
  const listeners = keyedListeners();
  // One task: time for the commit that draws the full form, or draws it again, to claim the hold.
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

export function useTurnDrawnFull(turn: string): boolean {
  const drawn = useContext(TurnsDrawnFull);
  const { turns } = useContext(ReasoningThread);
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

export function FullTurn({ children, turn }: { children: ReactNode; turn: string }): ReactNode {
  const drawn = useContext(TurnsDrawnFull);
  const { turns } = useContext(ReasoningThread);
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

export function useSwapWhenNear(turn: string, root: RefObject<HTMLElement | null>): void {
  const { turns } = useContext(ReasoningThread);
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
    // A turn near as it mounts gets no report to take the hold in.
    hold.take();
    const swap = () => drawn.swap(turn, hold.handOver());
    if (!theReaderIsScrolling()) {
      swap();
      return;
    }
    return watchTheReadersScroll(swap);
  }, [drawn, hold, near, readerIn, root, turn]);
  const left = useCallback(() => setReaderIn(false), []);
  useReaderLeaves(readerIn, root, left);
}
