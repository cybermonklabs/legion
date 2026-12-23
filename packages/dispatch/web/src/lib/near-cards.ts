import { useEffect, useLayoutEffect, useReducer, useRef, useState } from "react";

import { keyedListeners } from "./keyed-listeners";

/**
 * Which cards of a long list have come near the screen, so a card far from it holds work it
 * would otherwise do as it is drawn. The Conversation's list holds the reads of the references a
 * card draws (`HeldUntilNear`, `features/conversation/held-until-near.tsx`): the largest issue's
 * list draws a thousand cards in a few seconds, and without the hold every reference of every
 * card would read its target, though the reader has scrolled to none of them. The agent live view
 * holds the parse of each turn's reasoning (`ReasoningBody`, `features/agent-view/`): it opens
 * every part a replay holds, a hundred and more.
 *
 * One `IntersectionObserver` watches each top-level card of the list as it is drawn, which the
 * list's own change of children says (a `MutationObserver` of the list, as
 * `features/conversation/use-follow-latest.ts` watches its newest card), with a margin of two
 * screens above and below the screen (`NEAR_MARGIN`): the page's, or that of the scroller the
 * list is drawn in, since an observer of the page's screen sees nothing of a card its own
 * scroller clips, and a scroller's margins are read in pixels of its height, again whenever its
 * height changes. A card that comes inside it is near, and its work runs before a scroll brings
 * it on screen. In the Conversation it is near for good; a list that names a wider band
 * (`NearCardsWatch.release`) has a second observer count a near card far again once it leaves
 * that band, so its work is let go while the reader is far from it, and the gap between the two
 * margins keeps a card at the edge from flipping. A screenful of cards where the reader starts
 * (`FIRST_CARDS`) is near as it is drawn, so a short list holds nothing, and so is every card of
 * a page whose browser reports no intersections (`IntersectionObserver` not defined); a band lets
 * a card where the reader started go once it leaves the band, as it does any other.
 */

/** How many cards where the reader starts are near as they are drawn: a screenful of cards at any
 *  width, which do their work as they are drawn. */
export const FIRST_CARDS = 20;

/** How far above and below the screen a card counts as near: two screens each way. */
const NEAR_MARGIN = "200% 0px";

/** `margin`, a root margin of percents of the screen above and below it (`"200% 0px"`), in pixels
 *  of `root`'s height. The specification resolves a percent root margin against the root's width,
 *  even on its vertical edges, and engines differ
 *  (https://github.com/w3c/IntersectionObserver/issues/391). A root not laid out keeps the
 *  percents. */
function marginOf(margin: string, root: Element | null): string {
  const percent = /^(-?\d+(?:\.\d+)?)% 0px$/.exec(margin);
  if (root === null || percent === null || root.clientHeight <= 0) return margin;
  return `${(Number(percent[1]) / 100) * root.clientHeight}px 0px`;
}

/** The cards of one list that have come near the screen (`useNearCards`). */
export interface NearCards {
  /** Whether any card can be held: the browser reports intersections. */
  readonly watches: boolean;
  /** Whether the card `id` has come near the screen, or was kept near. */
  near(id: string): boolean;
  /** Whether a band let the card `id` go since it was last near: a kept card is near until then. */
  released(id: string): boolean;
  /** Counts the card `id` near, as one of the cards where the reader starts. */
  keep(id: string): void;
  /** Tells `listener` when the card `id` comes near or goes far, until the function it answers
   *  is called. */
  subscribe(id: string, listener: () => void): () => void;
}

/** Nearness for a view that watches nothing, as outside a list: every card near, none held. */
export const NO_NEAR_CARDS: NearCards = {
  keep: () => {},
  near: () => true,
  released: () => false,
  subscribe: () => () => {},
  watches: false,
};

/** Which cards a store watches, and against which screen. */
export interface NearCardsWatch {
  /** The attribute that names a card, such as the Conversation's `data-turn`. */
  readonly attribute: string;
  /** The scroller the list is drawn in, whose screen a card comes near; the page's where null. */
  readonly root: Element | null;
  /** How far above and below the screen a near card may go before it is far again, as a root
   *  margin wider than `NEAR_MARGIN`; a card that comes near is near for good where unset. */
  readonly release?: string;
}

/** `NearCards`, with the watch of a list it is handed and the two reports its observers make. */
export interface NearCardsStore extends NearCards {
  /** Watches the cards of `list`, those drawn now and each drawn later, until the function it
   *  answers is called. */
  watch(list: HTMLElement, cards: NearCardsWatch): () => void;
  /** The screen's report that the card `id` came near: near, and no longer let go. */
  cameNear(id: string): void;
  /** A band's report that the card `id` left it: far, and let go until the screen reports it
   *  near again. */
  wentFar(id: string): void;
}

export function nearCardsStore(): NearCardsStore {
  const near = new Set<string>();
  // The cards the band let go since they were last near: `keep` counts none of them near again,
  // since only the screen's report brings a card back near once the band has let it go.
  const released = new Set<string>();
  const listeners = keyedListeners();
  /** Counts the card `id` near, telling its listeners where it was not. */
  const countNear = (id: string) => {
    if (near.has(id)) return;
    near.add(id);
    listeners.tell(id);
  };
  const cameNear = (id: string) => {
    released.delete(id);
    countNear(id);
  };
  const wentFar = (id: string) => {
    if (!near.delete(id)) return;
    released.add(id);
    listeners.tell(id);
  };
  const watches = typeof IntersectionObserver === "function";
  // What a watched list does with a card `keep` marks near: watch it as any near card.
  let keptNear: ((id: string) => void) | null = null;
  return {
    watches,
    near: (id) => near.has(id),
    released: (id) => released.has(id),
    keep: (id) => {
      if (released.has(id) || near.has(id)) return;
      countNear(id);
      keptNear?.(id);
    },
    subscribe: listeners.subscribe,
    cameNear,
    wentFar,
    watch: (list, { attribute, release, root }) => {
      if (!watches) return () => {};
      let screen: IntersectionObserver | null = null;
      let band: IntersectionObserver | null = null;
      // Each card drawn now, by the id that names it, so a card `keep` marks near after it was
      // drawn moves from the screen's observer to the band's, as one the screen reports does.
      const drawnCards = new Map<string, Element>();
      const observe = (card: Node) => {
        if (!(card instanceof Element)) return;
        const id = card.getAttribute(attribute);
        if (id === null) return;
        drawnCards.set(id, card);
        if (!near.has(id)) screen?.observe(card);
        else band?.observe(card);
      };
      let margins = "";
      // The observers of the root's margins now, made again when its height changes them; a
      // report an observer made before it was replaced is not read.
      const watchMargins = () => {
        const nearMargin = marginOf(NEAR_MARGIN, root);
        const releaseMargin = release === undefined ? undefined : marginOf(release, root);
        if (`${nearMargin}|${releaseMargin}` === margins) return;
        margins = `${nearMargin}|${releaseMargin}`;
        screen?.disconnect();
        band?.disconnect();
        const nearScreen = new IntersectionObserver(
          (entries) => {
            if (nearScreen !== screen) return;
            for (const entry of entries) {
              if (!entry.isIntersecting) continue;
              nearScreen.unobserve(entry.target);
              band?.observe(entry.target);
              const id = entry.target.getAttribute(attribute);
              if (id !== null) cameNear(id);
            }
          },
          { root, rootMargin: nearMargin }
        );
        const releaseBand =
          releaseMargin === undefined
            ? null
            : new IntersectionObserver(
                (entries, observer) => {
                  if (observer !== band) return;
                  for (const entry of entries) {
                    const id = entry.target.getAttribute(attribute);
                    if (entry.isIntersecting || id === null || !near.has(id)) continue;
                    observer.unobserve(entry.target);
                    nearScreen.observe(entry.target);
                    wentFar(id);
                  }
                },
                { root, rootMargin: releaseMargin }
              );
        screen = nearScreen;
        band = releaseBand;
        for (const card of drawnCards.values()) observe(card);
      };
      watchMargins();
      keptNear = (id) => {
        const card = drawnCards.get(id);
        if (card === undefined) return;
        screen?.unobserve(card);
        band?.observe(card);
      };
      for (const card of list.children) observe(card);
      const resized =
        root !== null && typeof ResizeObserver === "function"
          ? new ResizeObserver(watchMargins)
          : null;
      if (root !== null) resized?.observe(root);
      const drawn = new MutationObserver((records) => {
        for (const record of records) {
          record.addedNodes.forEach(observe);
          record.removedNodes.forEach((card) => {
            if (!(card instanceof Element)) return;
            const id = card.getAttribute(attribute);
            if (id !== null && drawnCards.get(id) === card) drawnCards.delete(id);
            screen?.unobserve(card);
            band?.unobserve(card);
          });
        }
      });
      drawn.observe(list, { childList: true });
      return () => {
        keptNear = null;
        drawn.disconnect();
        resized?.disconnect();
        screen?.disconnect();
        band?.disconnect();
        screen = null;
        band = null;
      };
    },
  };
}

/** The near cards of `list`, watched for as long as it is mounted; one store for the list's life,
 *  so a card that came near stays near while the list is drawn again. `cards` is read when
 *  `list` changes. */
export function useNearCards(list: HTMLElement | null, cards: NearCardsWatch): NearCards {
  const [store] = useState(nearCardsStore);
  const { attribute, release, root } = cards;
  useEffect(
    () => (list === null ? undefined : store.watch(list, { attribute, release, root })),
    [attribute, list, release, root, store]
  );
  return store;
}

/**
 * Whether the card `id` is near the screen, or is one of the cards where the reader starts
 * (`kept`, `FIRST_CARDS`) and no band has let it go since it was last near; always where the
 * browser reports no intersections.
 * A card that comes near or goes far draws again the component that reads it, and nothing else.
 * The subscription is taken in the commit that draws the card, and a report that came between
 * that render and its commit draws the card again too, so none is missed. `comingNear` and
 * `goingFar` are called before the component draws again, in the report's call or in that
 * commit: what must happen before the card's work changes the page, such as a hold on the
 * reader's line, or a reading of what the work drew.
 */
export function useCardNear(
  cards: NearCards,
  id: string,
  kept: boolean,
  comingNear?: () => void,
  goingFar?: () => void
): boolean {
  const coming = useRef(comingNear);
  coming.current = comingNear;
  const going = useRef(goingFar);
  going.current = goingFar;
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  const nearAtDraw = cards.near(id);
  // A kept card is near from its first draw, before the list's watch counts it, and stays near
  // once cards drawn beside it move it out of the kept screenful, until a band lets it go.
  // `comingNear` knows whether the card was drawn held, and so whether it needs a hold;
  // `goingFar` reads what the card drew, for when it is held again.
  useLayoutEffect(() => {
    const before = cards.near(id);
    if (kept) cards.keep(id);
    const changed = () => {
      if (!cards.near(id)) going.current?.();
      else coming.current?.();
      drawAgain();
    };
    if (before !== nearAtDraw) changed();
    return cards.subscribe(id, changed);
  }, [cards, id, kept, nearAtDraw]);
  return nearAtDraw || isKeptNear(cards, id, kept);
}

/** Whether the card `id` counts as near though no report says so: one of the cards where the
 *  reader starts (`kept`) that no band has let go, or any card where the browser reports no
 *  intersections. */
export function isKeptNear(cards: NearCards, id: string, kept: boolean): boolean {
  return (kept && !cards.released(id)) || !cards.watches;
}
