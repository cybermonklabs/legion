import { useEffect } from "react";

import { moveTheBox, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

/** The card held still: the card, the box in the drawer that scrolls it, its top on the screen
 *  when it was taken, and where its box stood then or where the keeper last left it. */
interface HeldCard {
  readonly box: HTMLElement;
  readonly card: HTMLElement;
  left: number;
  readonly top: number;
}

/** The card in `drawer` that holds the focus, and the box in the drawer that scrolls it.
 *  `undefined` where the focus is in no card of the drawer, or where no box in the drawer
 *  scrolls the card: Details is fixed to the screen, so no scroll of the page moves it. */
function focusedCard(drawer: HTMLElement): HeldCard | undefined {
  const focus = document.activeElement;
  const card =
    focus !== null && drawer.contains(focus)
      ? focus.closest<HTMLElement>("[data-margin-item]")
      : null;
  if (card === null || !drawer.contains(card)) {
    return undefined;
  }
  const box = whatScrolls(card);
  if (box === null || !drawer.contains(box)) {
    return undefined;
  }
  return { box, card, left: whereTheReaderIs(box), top: card.getBoundingClientRect().top };
}

/**
 * Keeps the card that holds the focus in Details on the same line of the reader's screen while
 * its place in Details moves. Returns the stop.
 *
 * A card's place in Details is its mark's top in the page's layout (`cardTopOnIssuePage`,
 * `margin-card-top.ts`), and the card stack moves the card's wrapper to it by the wrapper's
 * `style.top` (`useCardStack`, `card-stack.ts`). A picture that loads above the mark grows that
 * place. The document's own keeper holds the mark still by scrolling the document's box
 * (`keepTheReadersPlace`, `readers-place.ts`). But on the new page Details is a fixed drawer
 * (`DetailsDrawer`, `Margin.tsx`), and no scroll of the document moves it. So the card goes down
 * Details by what the picture added, and nothing brings it back: the Reply box the reader pressed
 * leaves the screen. Chromium's own scroll anchoring does not answer it: the card's
 * wrapper changes its own `top`, which suppresses it.
 *
 * On today's page the margin scrolls with the page, so the page keeper's correction moves the
 * card with its mark, and the Reply box stays on screen.
 *
 * The card held is the one the focus is in: a reader who pressed the card, or who is typing a
 * reply in it. A focus in Details but in no card holds nothing. The card is taken afresh when
 * the focus moves, and when somebody else - the reader, or another keeper - scrolls a box in
 * Details: where that left the box is the reader's place, and it is never undone. The
 * correction is made in the microtask after the commit that moved the card, before the page is
 * painted. It is not made while the reader's own scroll is still moving, which a write would end
 * in the engine that animates it: the keeper watches for that scroll (`watchTheReadersScroll`,
 * `readers-scroll.ts`) and checks the card once it ends, so a move skipped meanwhile is made
 * then. A card that has left the page, or that is drawn with no box - Details closed and
 * `hidden` - is taken afresh, and nothing is written.
 */
export function keepTheFocusedCard(drawer: HTMLElement): () => void {
  let held = focusedCard(drawer);
  const take = () => {
    held = focusedCard(drawer);
  };
  // A `focusout` is told before the next element has the focus, so where the focus went is read
  // a microtask later, and a `focusin` is read the same way.
  const focusMoved = () => {
    queueMicrotask(take);
  };
  // A scroll that leaves the held card's box where the keeper left it is the keeper's own. Any
  // other scroll of a box in Details is somebody else's, and the card is taken from where it
  // left them.
  const scrolled = (event: Event) => {
    if (
      held !== undefined &&
      event.target === held.box &&
      whereTheReaderIs(held.box) === held.left
    ) {
      return;
    }
    take();
  };
  const check = () => {
    const kept = held;
    // No card to keep, a card that has left the page or is drawn with no box, or a box that
    // somebody else has scrolled: the card is taken afresh and nothing is written.
    if (
      kept === undefined ||
      !kept.card.isConnected ||
      kept.card.getClientRects().length === 0 ||
      whereTheReaderIs(kept.box) !== kept.left
    ) {
      take();
      return;
    }
    if (theReaderIsScrolling()) {
      return;
    }
    const moved = kept.card.getBoundingClientRect().top - kept.top;
    if (moved !== 0) {
      moveTheBox(kept.box, moved);
      kept.left = whereTheReaderIs(kept.box);
    }
  };
  // The card stack moves a card by its wrapper's `style.top`, and a card drawn or taken away
  // moves the ones under it. A mutation is told in the microtask after the task that made it,
  // before the page is painted.
  const mutations = new MutationObserver(check);
  mutations.observe(drawer, {
    attributeFilter: ["style"],
    attributes: true,
    childList: true,
    subtree: true,
  });
  drawer.addEventListener("focusin", focusMoved);
  drawer.addEventListener("focusout", focusMoved);
  // `capture`, because a box's scroll does not bubble; `passive`, because this reads the box and
  // moves nothing.
  drawer.addEventListener("scroll", scrolled, { capture: true, passive: true });
  // The reader's own scroll pauses the keeper while it moves (`theReaderIsScrolling`), and its
  // end checks the card again.
  const release = watchTheReadersScroll(() => check());
  return () => {
    mutations.disconnect();
    drawer.removeEventListener("focusin", focusMoved);
    drawer.removeEventListener("focusout", focusMoved);
    drawer.removeEventListener("scroll", scrolled, true);
    release();
  };
}

/** Keeps the focused card of `drawer`, Details' `aside`, where it stands on the screen
 *  (`keepTheFocusedCard`) for as long as the drawer is on the page. */
export function useDetailsCardKeeper(drawer: HTMLElement | null): void {
  useEffect(() => {
    if (drawer === null) return;
    return keepTheFocusedCard(drawer);
  }, [drawer]);
}
