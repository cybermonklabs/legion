import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";

/** The room between two cards one region of the margin stacks, in pixels. */
const CARD_GAP = 8;

/**
 * Where the column the cards stand in starts, in viewport terms, with the margin's scroll taken
 * back out: the top of the margin's own scrollport, not the top of the cards' region inside it.
 *
 * A card's `top` is an offset inside the region's content, and the region may start well down
 * the margin's scroll: today's issue page draws the sidebar's groups above Comments and Pinned
 * (the design's 11.2), 1,122 px of them at 1280 px. Measured from the region's own box, every
 * mark above that room wanted a place above the region's start, which the stack clamps away, so
 * each such card stacked at the region's start instead of standing against its mark (the margin
 * rows of `e2e/deep-links.e2e.ts`). Measured from the scrollport, the mark's offset is the one
 * it has in the document's own layout, whatever stands over the cards; the margin's landing
 * scrolls that room out of the way, so the card stands at its mark (`useCardHold.ts`).
 *
 * The scrollport's own box is where the measurement starts because it does not move when the
 * margin scrolls: measuring against the region's *current* box folded that scroll into the
 * placement - the margin scrolled a linked card into view, the next relayout placed the card
 * that much lower, the column grew, and the correction scrolled further still - which adding
 * the scroll of every port above it undid. A page scroll moves the mark and this box together,
 * so it cancels on its own. One read per layout pass: the answer is the same for every card in
 * it.
 */
function regionOrigin(region: HTMLElement): number {
  const root = region.ownerDocument.documentElement;
  for (let node = region.parentElement; node !== null && node !== root; node = node.parentElement) {
    const { overflowY } = getComputedStyle(node);
    if (overflowY === "auto" || overflowY === "scroll") {
      return node.getBoundingClientRect().top;
    }
  }
  return region.getBoundingClientRect().top;
}

/** One region's stack of cards (`useCardStack`). */
export interface CardStack {
  /** The ref of each card's box, by its key, which the stack reads the card's height from. */
  readonly cardRef: (key: string) => (element: HTMLDivElement | null) => void;
  /** How tall the region stands: the bottom of its lowest card. */
  readonly height: number;
  /** The ref of the region the cards are stacked in, whose origin each card is placed from. */
  readonly region: RefObject<HTMLElement | null>;
  /** A card's top inside the region, by its key: where the stack placed it, and the region's top
   *  for a card it has not placed yet, for the one commit before its pass, which runs before the
   *  page is painted. One rule for every region, so none places a card by a read of its own. */
  readonly topOf: (key: string) => number;
}

/**
 * The cards of one region of the margin - the anchored comments (`ThreadList.tsx`), the
 * decisions beside the blocks they shaped (`DecisionCard.tsx`) - stacked down it in their order:
 * each at the height it wants beside the document (`wantedTop`, read against the region's own
 * origin, `regionOrigin`), below the card before it where the two would overlap, and below the
 * card before it for one that wants no height yet. The tops and the region's height are read in
 * one pass, again whenever a card resizes, so the region follows a card the moment it changes.
 * Read at render instead, the height held a card's height from the render before: a reply
 * composer's picker that opened and closed inside a card left the region its open height, until
 * an unrelated render - the hover a pointer makes on its way to Send - read it again and the
 * margin's scroll clamped under the press. A pass that reads the same tops hands back the map
 * the stack already holds, so it draws no card again. A pass reads nothing while the region is
 * not drawn, which it is not while it holds no card. `keyOf` and `wantedTop` must keep one
 * identity while what they answer stays the same (`useCallback`), or every render reads again.
 */
export function useCardStack<Card>(
  cards: readonly Card[],
  keyOf: (card: Card) => string,
  wantedTop: (card: Card, origin: number) => number | undefined
): CardStack {
  const region = useRef<HTMLElement | null>(null);
  const boxes = useRef(new Map<string, HTMLDivElement>());
  const [tops, setTops] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [height, setHeight] = useState(0);
  const measure = useCallback(() => {
    if (region.current === null) return;
    const origin = regionOrigin(region.current);
    const next = new Map<string, number>();
    let bottom = 0;
    for (const card of cards) {
      const key = keyOf(card);
      const top = Math.max(wantedTop(card, origin) ?? bottom, bottom);
      next.set(key, top);
      bottom = top + (boxes.current.get(key)?.offsetHeight ?? 0) + CARD_GAP;
    }
    setTops((current) =>
      current.size === next.size && [...next].every(([key, top]) => current.get(key) === top)
        ? current
        : next
    );
    setHeight(bottom);
  }, [cards, keyOf, wantedTop]);
  useLayoutEffect(() => {
    measure();
  }, [measure]);
  useLayoutEffect(() => {
    const observer = new ResizeObserver(measure);
    for (const box of boxes.current.values()) {
      observer.observe(box);
    }
    return () => observer.disconnect();
  }, [measure]);
  const cardRef = useCallback(
    (key: string) => (element: HTMLDivElement | null) => {
      if (element === null) {
        boxes.current.delete(key);
      } else {
        boxes.current.set(key, element);
      }
    },
    []
  );
  const topOf = useCallback((key: string) => tops.get(key) ?? 0, [tops]);
  return { cardRef, height, region, topOf };
}
