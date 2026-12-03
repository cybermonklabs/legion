import { useEffect } from "react";

import { moveTheBox, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling } from "../doc/readers-scroll";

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
 * Details by what the picture added, and nothing brings it back. A probe at 1440 px (builds Job
 * `e2e-rows-72jvw`) read a document with a 1,200 px picture at entry 370 and a comment anchored
 * at entry 390, whose card the reader had pressed. 240 ms after the press the card's top stood
 * 468 px down the screen and its Reply box's 637 px. The picture was drawn at 304 ms, and the
 * document's keeper scrolled the document's box 1,176 px, from 17,512 to 18,688, so the mark
 * stayed at 470 to 471 px. At 442 ms the card stood at 1,645 px and its Reply box at 1,814 px,
 * off the screen, with Details' box still at 17,723 (`e2e/issue-page-n-documents.e2e.ts`, "a
 * press on a document's thread card in Details leaves its Reply box on screen when a picture
 * above its anchor loads after the press"). Chromium's own scroll anchoring does not answer
 * it: the card's wrapper changes its own `top`, which suppresses it.
 *
 * On today's page the margin scrolls with the page, so the page keeper's correction moves the
 * card with its mark, and the Reply box stays on screen.
 *
 * The card held is the one the focus is in: a reader who pressed the card, or who is typing a
 * reply in it. A focus in Details but in no card holds nothing. The card is taken afresh when
 * the focus moves, and when somebody else - the reader, or another keeper - scrolls a box in
 * Details: where that left the box is the reader's place, and it is never undone. The
 * correction is made in the microtask after the commit that moved the card, before the page is
 * painted. It is not made while the reader's own scroll is still moving
 * (`theReaderIsScrolling`, `readers-scroll.ts`), which a write would end. A card that has left
 * the page, or that is drawn with no box - Details closed and `hidden` - is taken afresh, and
 * nothing is written.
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
  return () => {
    mutations.disconnect();
    drawer.removeEventListener("focusin", focusMoved);
    drawer.removeEventListener("focusout", focusMoved);
    drawer.removeEventListener("scroll", scrolled, true);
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
