import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { beginPlacementWork, endPlacementWork, type PlacementToken } from "../doc/placement-time";
import { usePlacementReports } from "./margin-context";
import type { MarkPlacement, PlacementMap } from "./useMarginItems";

/** The room between two cards one region of the margin stacks, in pixels. */
const CARD_GAP = 8;

/**
 * Where the anchored region's own content starts, in viewport terms, with the margin's scroll
 * taken back out. A card's `top` is an offset inside that content, so measuring a mark against
 * the region's *current* box folds the margin's scroll into the placement: the margin scrolls a
 * linked card into view, the next relayout places the card that much lower, the column grows,
 * and the correction scrolls further still. Subtracting the scroll of every scrollport above the
 * region leaves the mark's offset in the document's own layout, which is all a placement may
 * depend on. One read per layout pass: the answer is the same for every card in it.
 */
function regionOrigin(region: HTMLElement): number {
  let scrolled = 0;
  const root = region.ownerDocument.documentElement;
  for (let node = region.parentElement; node !== null && node !== root; node = node.parentElement) {
    scrolled += node.scrollTop;
  }
  return region.getBoundingClientRect().top + scrolled;
}

/** One region's stack of cards (`useCardStack`). */
export interface CardStack {
  /** The ref of each card's box, by its key, which the stack reads the card's height from. */
  readonly cardRef: (key: string) => (element: HTMLDivElement | null) => void;
  /** How tall the region stands: the bottom of its lowest card plus the gap below it
   *  (`CARD_GAP`). */
  readonly height: number;
  /** The ref of the region the cards are stacked in, whose origin each card is placed from. */
  readonly region: RefObject<HTMLElement | null>;
  /** A card's top inside the region, by its key: where the stack placed it, and the region's top
   *  for a card it has not placed yet, for the one commit before its pass, which runs before the
   *  page is painted. One rule for every region, so none places a card by a read of its own. */
  readonly topOf: (key: string) => number;
}

/** A card's placement as reported, and the box its `top` is measured from: the one the map it
 *  was read from names (`PlacementMap.root`), which a live editor's published map does. */
export interface ReportedPlacement {
  readonly placement: MarkPlacement;
  readonly root: HTMLElement;
}

/** What `placements` reports for `id`, with the box the report is measured from, and nothing from
 *  a map that names no box, such as the empty one the margin holds before a document reports. */
export function reportedPlacement(
  placements: PlacementMap,
  id: string
): ReportedPlacement | undefined {
  const { root } = placements;
  if (root === undefined) return undefined;
  const placement = placements.get(id);
  return placement === undefined ? undefined : { placement, root };
}

/**
 * One region's cards, in the order the caller passes them (`cards`): the stack does not sort
 * them into document order. Each card sits at its wanted top, moved down only to leave 8 px
 * (`CARD_GAP`) below the preceding card. A card with no placement yet stacks below the card
 * before it.
 *
 * A placement pass runs after every commit and at each of the editor's placement reports, and
 * while the region is drawn it reads the region's current origin. Each report names the box it
 * was measured from (`ReportedPlacement.root`: a live editor publishes each placement from its
 * snapshot, local to its own box), and its card wants the report's `top` plus that box's current
 * top. The pass reads each such box once and reads no anchor, so moving the editor or the region
 * still moves the card and no card costs a read of its own. A report that changes no placement
 * changes none of the margin's state, so no commit follows it, and the pass still runs for it: a
 * region that opens above the stack, or content above the editor that moves it down the page,
 * moves the card while every placement stays the same.
 *
 * Existing cards keep their last drawn heights during a placement pass: Markdown layout effects
 * can replace portal text before a nested commit restores it, so that pass can see intermediate
 * heights. `cardRef` keeps one ref for each key: a new ref on each render would detach the box,
 * drop its kept height and seed that height again from such an intermediate layout. The
 * lifetime ResizeObserver's own callback reads only the card boxes and restacks the cards from
 * the wanted tops of the last placement pass. It commits changed tops synchronously, before
 * that frame is painted, since an ordinary React update there can leave the old tops on screen
 * with the new heights. That commit runs a placement pass, as every commit does.
 */
export function useCardStack<Card>(
  cards: readonly Card[],
  keyOf: (card: Card) => string,
  placementOf: (card: Card) => ReportedPlacement | undefined
): CardStack {
  const region = useRef<HTMLElement | null>(null);
  const listenToReports = usePlacementReports();
  const boxes = useRef(new Map<string, HTMLDivElement>());
  const heights = useRef(new Map<string, number>());
  const wanted = useRef(new Map<string, number | undefined>());
  const observer = useRef<ResizeObserver | null>(null);
  const refs = useRef(new Map<string, (element: HTMLDivElement | null) => void>());
  const [tops, setTops] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [height, setHeight] = useState(0);
  const stack = useCallback(() => {
    const next = new Map<string, number>();
    let bottom = 0;
    for (const [key, want] of wanted.current) {
      const top = Math.max(want ?? bottom, bottom);
      next.set(key, top);
      bottom = top + (heights.current.get(key) ?? 0) + CARD_GAP;
    }
    setTops((current) => {
      if (current.size !== next.size) return next;
      for (const [key, top] of next) {
        if (current.get(key) !== top) return next;
      }
      return current;
    });
    setHeight(bottom);
  }, []);
  // The pass of the latest render, which a report runs between commits.
  const place = useRef(() => {});
  const placeCards = () => {
    const next = new Map<string, number | undefined>();
    let changed = false;
    if (region.current !== null) {
      const origin = regionOrigin(region.current);
      // The top of each box a report is measured from: one read of each a pass.
      const boxTops = new Map<HTMLElement, number>();
      const boxTop = (box: HTMLElement): number => {
        let top = boxTops.get(box);
        if (top === undefined) {
          top = box.getBoundingClientRect().top;
          boxTops.set(box, top);
        }
        return top;
      };
      const keys = wanted.current.keys();
      changed = wanted.current.size !== cards.length;
      for (const card of cards) {
        const key = keyOf(card);
        const reported = placementOf(card);
        const want =
          reported === undefined
            ? undefined
            : reported.placement.top + boxTop(reported.root) - origin;
        next.set(key, want);
        if (keys.next().value !== key || wanted.current.get(key) !== want) changed = true;
        const box = boxes.current.get(key);
        if (box !== undefined && !heights.current.has(key)) {
          heights.current.set(key, box.getBoundingClientRect().height);
          changed = true;
        }
      }
    }
    wanted.current = next;
    if (changed) stack();
    for (const key of refs.current.keys()) {
      if (!wanted.current.has(key)) refs.current.delete(key);
    }
  };
  useLayoutEffect(() => {
    place.current = placeCards;
    place.current();
  });
  useLayoutEffect(() => listenToReports(() => place.current()), [listenToReports]);
  useLayoutEffect(() => {
    const sizes = new ResizeObserver(() => {
      const cardSizes = beginPlacementWork("sizes");
      let changed = false;
      for (const [key, box] of boxes.current) {
        const drawn = box.getBoundingClientRect().height;
        if (heights.current.get(key) !== drawn) {
          heights.current.set(key, drawn);
          changed = true;
        }
      }
      if (changed) flushSync(stack);
      endPlacementWork(cardSizes);
    });
    observer.current = sizes;
    for (const box of boxes.current.values()) sizes.observe(box);
    return () => {
      observer.current = null;
      sizes.disconnect();
    };
  }, [stack]);
  const cardRef = useCallback((key: string) => {
    let ref = refs.current.get(key);
    if (ref === undefined) {
      let held: HTMLDivElement | null = null;
      ref = (element: HTMLDivElement | null) => {
        if (held === element) return;
        if (held !== null) {
          observer.current?.unobserve(held);
          boxes.current.delete(key);
          heights.current.delete(key);
        }
        held = element;
        if (element !== null) {
          boxes.current.set(key, element);
          observer.current?.observe(element);
        }
      };
      refs.current.set(key, ref);
    }
    return ref;
  }, []);
  const topOf = useCallback((key: string) => tops.get(key) ?? 0, [tops]);
  return { cardRef, height, region, topOf };
}

/** Starts timing a card list's render as placement work ("cards"), unless the list draws no
 *  cards: the list calls it first in its render and ends it with `useCardRenderEnd`. */
export function beginCardRender(drawsCards = true): PlacementToken | undefined {
  return drawsCards ? beginPlacementWork("cards") : undefined;
}

/** Ends `beginCardRender`'s timing in a layout effect that the list declares after its other
 *  hooks, `useCardStack`'s among them, so that it runs last of the list's layout effects:
 *  production React omits Profiler durations, and that effect follows the cards' commit and the
 *  stack's placement pass. */
export function useCardRenderEnd(cardRender: PlacementToken | undefined): void {
  useLayoutEffect(() => endPlacementWork(cardRender));
}
