import { type RefObject, useEffect, useLayoutEffect, useState } from "react";
import {
  giveAnchoringBack,
  inlineAnchoring,
  moveTheBox,
  turnAnchoringOff,
  whereTheReaderIs,
} from "../doc/readers-place";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { abortOnReaderAct } from "./reader-acts";

/**
 * How tall the band that stays at the top of the screen is right now, on the document element,
 * so anything that must not sit under it reads one number rather than guessing: the tree's
 * focused row scrolls clear of it, and a keyboard target is "on screen" only below this line
 * (`e2e/issue-page.ts`'s `onScreen`). From 761 px up the band is the identity block, the issue's
 * key and title; at 760 px and below the header scrolls away and the band is the filter row,
 * which stays (the prototype's `#hdr-sticky` and `#viewbar`). Unset while no identity block is
 * drawn.
 */
export const IDENTITY_HEIGHT_PROPERTY = "--issue-identity-height";

/** The widths the header scrolls away at and the filter row stays: the prototype's own media
 *  query, which the header's and the filter row's `max-[761px]:` classes repeat, Tailwind's
 *  `max-[761px]:` being a width under 761 px. */
export const HEADER_SCROLLS_QUERY = "(max-width: 760px)";

/** The mark the filter row's own element carries (`IssuePresets.tsx`), by which the band is found
 *  at the widths where the filter row is what stays. */
export const FILTER_ROW_ATTRIBUTE = "data-filter-row";

/** How far the page has to have scrolled before the identity block draws its soft shadow under
 *  its lower line, in CSS pixels: the prototype's own `scrollY > 40` for `#hdr-sticky.stuck`. */
export const CONDENSED_AFTER = 40;

/** How tall the box at the foot of the screen is while it is drawn - the one place to write,
 *  which `IssueComposer.tsx` publishes under this name on the document element - so a target
 *  brought on screen clears it as it clears the band at the top. Unset while no box is drawn. */
export const FOOT_HEIGHT_PROPERTY = "--issue-composer-height";

/** The attribute the box at the foot of the screen carries (`IssueComposer.tsx`), which
 *  `FOOT_BOX` selects, as `DETAILS_ATTRIBUTE` marks Details. */
export const FOOT_BOX_ATTRIBUTE = "data-foot-box";

/** The box at the foot of the screen. Where Details stands beside the outline, Tab goes from a
 *  row of the outline to the box and through it to Details, so the outline keeps the facts of the
 *  node the focus leaves for the box as it does for Details, until the focus leaves the box for
 *  the rest of the page (`IssueTree.tsx`'s `releaseFocus`, decision 570). */
export const FOOT_BOX = `[${FOOT_BOX_ATTRIBUTE}]`;

/** What references the issue, at the foot of the page (the design's 11.3,
 *  `features/issue/IssueReferencedBy.tsx`): the other box a Tab from a row passes through on
 *  its way to the sidebar. */
export const REFERENCED_BY_BOX = "[data-issue-references]";

/** Every box that stands between the outline and the sidebar, which the outline keeps the
 *  focused row's facts through: the box at the foot of the screen and what references the
 *  issue above it. */
export const BOXES_BELOW_THE_BODY = `${FOOT_BOX}, ${REFERENCED_BY_BOX}`;

/** The test id of the box at the foot of the screen (`IssueComposer.tsx`), by which a test finds
 *  it; the page finds it by `FOOT_BOX`. */
export const FOOT_BOX_TEST_ID = "issue-composer";

/** How far from the band a target is placed when it has to be scrolled to: enough that it does
 *  not sit flush against it. */
export const CLEARANCE = 8;

/**
 * Brings `element` inside the viewport, clear of the band that stays at the top of the screen
 * and of the box that stays at its foot, which is what "on screen" means on this page (R9): the
 * focused row of the tree after every move, and whatever a chord opens (`useIssueKeymap.ts`).
 * Each height is the one number its owner publishes rather than a measurement taken here, so
 * nothing guesses at it. An element already whole and clear is left where it is, so a key never
 * scrolls the page for nothing; one under the foot's box is scrolled up until its bottom clears
 * the box where it fits between the two, and to the top band otherwise.
 *
 * Details' drawer (`margin/Margin.tsx`) is a layer over the page, the block included, with a
 * scroll box of its own: a target inside it is brought into that box, and the page under it,
 * which scrolling could not move the target by, stays where the reader had it.
 */
export function bringOnScreen(element: HTMLElement): void {
  if (element.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null) {
    // The drawer is a fixed layer with a scroll box of its own: this brings a row of it into
    // that box, and moves no box the page's place-keeping watches.
    element.scrollIntoView({ block: "nearest" });
    return;
  }
  const published = getComputedStyle(document.documentElement);
  const height = (property: string) => {
    const value = Number.parseFloat(published.getPropertyValue(property));
    return Number.isFinite(value) ? value : 0;
  };
  const clear = height(IDENTITY_HEIGHT_PROPERTY);
  const floor = window.innerHeight - height(FOOT_HEIGHT_PROPERTY);
  const box = element.getBoundingClientRect();
  if (box.top >= clear && box.bottom <= floor) return;
  // The page itself, through the module that records where the page's own moves leave it, so a
  // landing correction watching the page reads this as the page's move, not the reader's.
  moveTheBox(
    null,
    box.bottom > floor && box.height <= floor - clear
      ? box.bottom - floor + CLEARANCE
      : box.top - clear - CLEARANCE
  );
}

/** What holds the page's own scroll through a move the page makes itself (`holdPageScroll`). */
export interface PageScrollHold {
  /** Says the move is written. The hold then ends once the move's own rendering update has run
   *  and the band has drawn itself for where the move left the page. */
  readonly settle: () => void;
  /** Ends the hold now. */
  readonly release: () => void;
}

/**
 * Holds the browser's own scroll anchoring off on the page for a move the page makes itself,
 * from before the change the move answers: Threads' list put back at the scroll it had, or a new
 * page of it brought to the list's top. Left on, the browser moves the page again for the layout
 * that change and the move cause. Once the move is written (`settle`), the hold lasts through the
 * move's own rendering update: two frames on, since a frame's callbacks run before that frame's
 * layout (`ViewportAnchor`'s `releaseAfterRendering`). Where the move crosses `CONDENSED_AFTER`,
 * it lasts until the header's scroll-priority render has drawn the band for the new place, which
 * can commit after those frames. What is drawn then is laid out before anchoring comes back. The
 * reader's first act, a change across `HEADER_SCROLLS_QUERY` and `release` end it at once.
 */
export function holdPageScroll(): PageScrollHold {
  const boxes = [document.documentElement, document.body];
  const held = inlineAnchoring(boxes);
  turnAnchoringOff(boxes);
  const header = document.querySelector<HTMLElement>("[data-issue-header]");
  const block =
    header?.querySelector<HTMLElement>("[data-identity-block]") ?? document.documentElement;
  const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
  let frame: number | undefined;
  let rendered = false;
  let released = false;
  const release = () => {
    if (released) return;
    released = true;
    if (frame !== undefined) cancelAnimationFrame(frame);
    changes.disconnect();
    acts.abort();
    narrow.removeEventListener("change", release);
    giveAnchoringBack(held);
  };
  const settled = () => {
    if (!rendered) return;
    if (
      header !== null &&
      !narrow.matches &&
      header.getAttribute("data-condensed") !== String(whereTheReaderIs(null) > CONDENSED_AFTER)
    ) {
      return;
    }
    // The attribute says the header's render committed, not that it was laid out: lay out what
    // is drawn now while anchoring is still off, so the browser never answers it.
    block.getBoundingClientRect();
    release();
  };
  const changes = new MutationObserver(settled);
  if (header !== null) changes.observe(header, { attributeFilter: ["data-condensed"] });
  const acts = abortOnReaderAct(release);
  narrow.addEventListener("change", release);
  return {
    release,
    settle: () => {
      if (released) return;
      if (frame !== undefined) cancelAnimationFrame(frame);
      rendered = false;
      frame = requestAnimationFrame(() => {
        frame = requestAnimationFrame(() => {
          frame = undefined;
          rendered = true;
          settled();
        });
      });
    },
  };
}

/**
 * Publishes the height of the band that stays at the top of the screen as
 * `IDENTITY_HEIGHT_PROPERTY` - `ref`, the identity block, from 761 px up, and the filter row at
 * 760 px and below, where the header scrolls away (`HEADER_SCROLLS_QUERY`) - and answers where
 * the page stands under the block. `scrolled` draws its lower line from the first pixel scrolled.
 * Past `CONDENSED_AFTER`, `condensed` draws the key and title in one slim line with a shadow.
 * Its height changes in that scroll-priority render, which can commit after an explicit scroll's
 * frame. The properties line under it is not in the block and scrolls away under it.
 *
 * The block draws its lower line, 1 px in the page's line colour, from the first pixel the page
 * scrolls, so the properties line passes under an edge and not under a cut (R22 of
 * dispatch://INFRA-3940), and its soft shadow once the page has scrolled more than
 * `CONDENSED_AFTER` pixels, as the prototype does. Both hold at the widths where it stays: at
 * 760 px and below it scrolls away with the page (`HEADER_SCROLLS_QUERY`), is never stuck, and
 * draws neither, and both are measured again when the width crosses that line.
 */
export function useIdentityBlock(ref: RefObject<HTMLElement | null>): {
  condensed: boolean;
  scrolled: boolean;
} {
  const [stuck, setStuck] = useState(false);
  const [scrolled, setScrolled] = useState(false);

  // The height is measured in a layout effect, so the first frame a reader sees already carries
  // it: a row placed against it on that frame would otherwise be placed against nothing. The
  // filter row is the page body's, drawn beside the header, so it is looked for at each reading
  // rather than once, and observed from when it is first found.
  useLayoutEffect(() => {
    const block = ref.current;
    if (block === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const sizes = new ResizeObserver(() => publish());
    let watched: Element | null = null;
    const publish = () => {
      const row = document.querySelector(`[${FILTER_ROW_ATTRIBUTE}]`);
      if (row !== watched) {
        if (watched !== null) sizes.unobserve(watched);
        if (row !== null) sizes.observe(row);
        watched = row;
      }
      const band = narrow.matches ? stickyAncestor(row) : block;
      document.documentElement.style.setProperty(
        IDENTITY_HEIGHT_PROPERTY,
        `${band === null ? 0 : Math.round(band.getBoundingClientRect().height)}px`
      );
    };
    sizes.observe(block);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    };
  }, [ref]);

  useEffect(() => {
    if (ref.current === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const measure = () => {
      // How far the page has scrolled under the block: nothing where the block scrolls with it.
      const under = narrow.matches ? 0 : whereTheReaderIs(null);
      setScrolled(under > 0);
      setStuck(under > CONDENSED_AFTER);
    };
    window.addEventListener("scroll", measure, { passive: true });
    window.addEventListener("resize", measure);
    narrow.addEventListener("change", measure);
    measure();
    return () => {
      window.removeEventListener("scroll", measure);
      window.removeEventListener("resize", measure);
      narrow.removeEventListener("change", measure);
    };
  }, [ref]);

  return { condensed: stuck, scrolled };
}

/** The element that stays at the top of the screen for `element`: itself or its nearest
 *  ancestor that is `position: sticky`, or null where none is. */
function stickyAncestor(element: Element | null): Element | null {
  for (let at = element; at !== null; at = at.parentElement) {
    if (getComputedStyle(at).position === "sticky") return at;
  }
  return null;
}
