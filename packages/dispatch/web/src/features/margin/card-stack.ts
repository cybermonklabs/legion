import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import { type RefObject, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { EDITOR_SELECTOR } from "../doc/editor-attributes";
import { usePlacementReports } from "./margin-context";
import type { MarkPlacement } from "./useMarginItems";

/** The room between two cards one region of the margin stacks, in pixels. */
const CARD_GAP = 8;

/**
 * The margin's own scrollport over the region the cards stand in: the first ancestor that
 * scrolls, and none where the region stands in the page's own scroll.
 *
 * Its top is where a card's height beside the document is measured from, with the margin's
 * scroll taken back out: the top of the margin's own scrollport, not the top of the cards'
 * region inside it.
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
function marginScrollport(region: HTMLElement): HTMLElement | null {
  const root = region.ownerDocument.documentElement;
  for (let node = region.parentElement; node !== null && node !== root; node = node.parentElement) {
    const { overflowY } = getComputedStyle(node);
    if (overflowY === "auto" || overflowY === "scroll") {
      return node;
    }
  }
  return null;
}

/**
 * The room the column keeps below its last card, so that its own start can be scrolled to the
 * top of the margin's scrollport: that top is where each card is placed from, and the landing
 * scrolls what stands over the column out of the way to put it there (`useCardHold.ts`). A
 * margin whose content from the column's start down does not fill its port cannot scroll that
 * far, and the landing clamps short of it: on today's issue page at 1280 px, whose sidebar
 * groups stand 1,122 px above the column, it clamped 130 px short and the linked card stood
 * 130 px below its mark (`e2e/deep-links.e2e.ts`).
 *
 * The room is the lesser of what stands over the column - all the margin ever has to scroll
 * past - and the port's own height, which is all that scrolling it away can take; past either
 * it would be room the reader scrolls through for nothing. What stands over the column is also
 * what keeps a port as tall as its own content, the compact sheet below 1280 px, from growing:
 * room read from such a port's height would make it taller and ask for more again, while the
 * room over its cards - its handle and its tabs - stays what it is. `portTop` is the port's top
 * as the pass that calls this read it (`useCardStack`'s `origin`).
 */
function endRoom(region: HTMLElement, port: HTMLElement | null, portTop: number): number {
  if (port === null) {
    return 0;
  }
  const above = region.getBoundingClientRect().top - portTop + port.scrollTop;
  return Math.min(above, port.clientHeight);
}

/** One region's stack of cards (`useCardStack`). */
export interface CardStack {
  /** The ref of each card's box, by its key, which the stack reads the card's height from. */
  readonly cardRef: (key: string) => (element: HTMLDivElement | null) => void;
  /** How tall the region stands: the greater of its lowest card's bottom plus `CARD_GAP` and
   *  the reserved end-room minimum (`endRoom`). */
  readonly height: number;
  /** The ref of the region the cards are stacked in, whose origin each card is placed from. */
  readonly region: RefObject<HTMLElement | null>;
  /** A card's top inside the region, by its key: where the stack placed it, and the region's top
   *  for a card it has not placed yet, for the one commit before its pass, which runs before the
   *  page is painted. One rule for every region, so none places a card by a read of its own. */
  readonly topOf: (key: string) => number;
}

/** A drawn anchor's offset inside its editor, independent of the editor and margin origins. */
interface MeasuredAnchor {
  element: Element;
  editor: HTMLElement;
  offset: number;
  pos: number;
  top: number;
}

/**
 * One region's cards, in the order the caller passes them (`cards`): the stack does not sort
 * them into document order. Each card sits at its wanted top, moved down only to leave 8 px
 * (`CARD_GAP`) below the preceding card. A card with no placement yet stacks below the card
 * before it, and one whose anchor is not drawn wants its report's own `top`.
 *
 * A card is placed by the element `elementOf` gives it, or, where folds hide that element, by
 * the element's outermost ancestor-or-self that a fold hides (`foldAnchor`), so that no box read
 * lays out what a fold hides.
 *
 * A placement pass runs after every commit and at each editor placement report, including a
 * report that keeps the margin's placements unchanged. While the region is drawn, it reads the
 * margin's scrollport origin, or the region's own top when there is no scrollport. Inside a
 * document editor, the effective anchor is read again only when that element, its editor or its
 * reported `pos`/`top` changes. Opening or closing a fold can change the effective anchor,
 * invalidating its cached offset even when the report stays equal. A changed reported `top` also
 * invalidates the offset when a fold hides or reveals the element itself. Otherwise the pass
 * keeps the anchor's offset inside the editor and adds the editor's current top. Moving the
 * editor or the box that supplies the origin still moves the card. The cached offset keeps a
 * remote character to at most one block box read per card (R3).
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
  placementOf: (card: Card) => MarkPlacement | undefined,
  elementOf: (card: Card) => HTMLElement | null
): CardStack {
  const region = useRef<HTMLElement | null>(null);
  const listenToReports = usePlacementReports();
  const boxes = useRef(new Map<string, HTMLDivElement>());
  const heights = useRef(new Map<string, number>());
  const wanted = useRef(new Map<string, number | undefined>());
  const anchors = useRef(new Map<string, MeasuredAnchor>());
  const observer = useRef<ResizeObserver | null>(null);
  const refs = useRef(new Map<string, (element: HTMLDivElement | null) => void>());
  const room = useRef(0);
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
    setHeight(Math.max(bottom, room.current));
  }, []);
  const place = useRef(() => {});
  const placeCards = () => {
    const next = new Map<string, number | undefined>();
    const nextAnchors = new Map<string, MeasuredAnchor>();
    let changed = false;
    if (region.current !== null) {
      const port = marginScrollport(region.current);
      const origin = (port ?? region.current).getBoundingClientRect().top;
      const nextRoom = endRoom(region.current, port, origin);
      const editorTops = new Map<HTMLElement, number>();
      const keys = wanted.current.keys();
      changed = wanted.current.size !== cards.length || room.current !== nextRoom;
      room.current = nextRoom;
      for (const card of cards) {
        const key = keyOf(card);
        const placement = placementOf(card);
        let want: number | undefined;
        if (placement !== undefined) {
          const drawn = elementOf(card);
          if (drawn === null) {
            want = placement.top;
          } else {
            const element = foldAnchor(drawn);
            const editor = element.closest<HTMLElement>(EDITOR_SELECTOR);
            if (editor === null) {
              want = element.getBoundingClientRect().top - origin;
            } else {
              let editorTop = editorTops.get(editor);
              if (editorTop === undefined) {
                editorTop = editor.getBoundingClientRect().top;
                editorTops.set(editor, editorTop);
              }
              let anchor = anchors.current.get(key);
              if (
                anchor === undefined ||
                anchor.element !== element ||
                anchor.editor !== editor ||
                anchor.pos !== placement.pos ||
                anchor.top !== placement.top
              ) {
                anchor = {
                  element,
                  editor,
                  offset: element.getBoundingClientRect().top - editorTop,
                  pos: placement.pos,
                  top: placement.top,
                };
              }
              nextAnchors.set(key, anchor);
              want = anchor.offset + editorTop - origin;
            }
          }
        }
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
    anchors.current = nextAnchors;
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
      let changed = false;
      for (const [key, box] of boxes.current) {
        const drawn = box.getBoundingClientRect().height;
        if (heights.current.get(key) !== drawn) {
          heights.current.set(key, drawn);
          changed = true;
        }
      }
      if (changed) flushSync(stack);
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
