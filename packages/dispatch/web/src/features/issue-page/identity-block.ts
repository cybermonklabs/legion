import { type RefObject, useEffect, useLayoutEffect, useState } from "react";
import { moveTheBox, whereTheReaderIs } from "../doc/readers-place";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

/**
 * How tall the band that stays at the top of the screen is right now, on the document element,
 * so anything that must not sit under it reads one number rather than guessing: the tree's
 * focused row scrolls clear of it, the Contents pane stands under it, and a keyboard target is
 * "on screen" only below this line (`e2e/issue-page.ts`'s `onScreen`). The view row stays at the
 * top of the screen at every width (`slots/view-row.tsx`, design part 3): from 761 px up the band
 * is the identity block, the issue's key and title, with the view row under it; at 760 px and
 * below the header scrolls away and the band is the view row alone (the prototype's
 * `#hdr-sticky` and `#viewbar`). Unset while no identity block is drawn.
 */
export const IDENTITY_HEIGHT_PROPERTY = "--issue-identity-height";

/** How tall the identity block alone is where it stays at the top of the screen, from 761 px up,
 *  and `0px` at 760 px and below, where it scrolls away: the view row sticks under it, at this
 *  height from the top (`slots/view-row.tsx`). Unset while no identity block is drawn. */
export const IDENTITY_BLOCK_HEIGHT_PROPERTY = "--issue-identity-block-height";

/** The widths the header scrolls away at, where the view row alone stays: the prototype's own
 *  media query, which the header's `min-[761px]:` classes repeat, Tailwind's `min-[761px]:`
 *  being a width of 761 px or more. */
export const HEADER_SCROLLS_QUERY = "(max-width: 760px)";

/** The mark the view row's own element carries (`IssuePresets.tsx`), by which the part of the
 *  band it makes is found: the row stays at the top of the screen at every width. */
export const FILTER_ROW_ATTRIBUTE = "data-filter-row";

/** How far the page has to have scrolled before the identity block draws its soft shadow under
 *  its lower line, in CSS pixels: the prototype's own `scrollY > 40` for `#hdr-sticky.stuck`. */
const CONDENSED_AFTER = 40;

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

/** The test id of the box at the foot of the screen (`IssueComposer.tsx`), by which a test finds
 *  it; the page finds it by `FOOT_BOX`. */
export const FOOT_BOX_TEST_ID = "issue-composer";

/** How far the heading line under the view row (`heading-line.tsx`) reaches below the band, on
 *  the document element, whether a line is drawn now or not: it comes as a group's first line
 *  passes under the row, so a row placed just under the band stood under it once the page had
 *  moved there. Unset while no view row draws the line. */
export const HEADING_LINE_HEIGHT_PROPERTY = "--issue-heading-line-height";

/** The room the heading line leaves above and below its press (`heading-line.tsx`): 4 px each, 8
 *  px above it by touch. A group's own heading is drawn in this room around a box of the press's
 *  height (`theme/classes.ts`'s `pageControlHeight`) as well, so it reaches as far down from the
 *  group's top as the line does from the view row's foot (the line's own rule hangs over the
 *  row's, `HeadingLine`): a group brought to the column's top, its top at that foot, starts its
 *  first row at or below the line's foot, whichever pointer the reader has (Decisions' parts,
 *  Verification's groups). It is written here and not in `heading-line.tsx`, since the views
 *  import it and that file reaches the views through the Contents frame, an import cycle. */
export const LINE_SPACE = "py-1 any-pointer-coarse:pt-2";

/** The selector of the heads of the groups the heading line names (`HeadingGroups.heads`), while
 *  a view offers it groups (`heading-line.tsx`); undefined while none does. */
let headingHeads: string | undefined;

/** Tells `bringOnScreen` the heads of the groups the heading line names now, or that it names
 *  none (`headingHeads`). */
export function publishHeadingHeads(heads: string | undefined): void {
  headingHeads = heads;
}

/** Whether the heading line stands over `element` where the page places it under the band: an
 *  element of a view that offers the line groups, which is no group's head and holds none. A head
 *  stands at the band's edge, where the line names its group in its place (`heading-line.tsx`'s
 *  `headingAt`): placed under the line, it would leave the line on the group before it. */
function underHeadingLine(element: HTMLElement): boolean {
  const heads = headingHeads;
  return heads !== undefined && !element.matches(heads) && element.querySelector(heads) === null;
}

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
 * What stays at the top of the screen holds the heading line under the view row too (design part
 * 3), wherever it stands over the element (`underHeadingLine`): its height is cleared as well
 * (`HEADING_LINE_HEIGHT_PROPERTY`), so the element stands whole under all that stays. An entry
 * of Decisions that "whole decision ›" landed on stood with its first 27 px under the line with
 * a mouse, 39 px by touch. A group's head clears the band alone.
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
  const height = publishedHeights();
  const clear =
    height(IDENTITY_HEIGHT_PROPERTY) +
    (underHeadingLine(element) ? height(HEADING_LINE_HEIGHT_PROPERTY) : 0);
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

/** A reader of the heights the page publishes on the document element, such as
 *  `IDENTITY_HEIGHT_PROPERTY` and `FOOT_HEIGHT_PROPERTY`, from one read of its computed style:
 *  each in px, and 0 where it is unset or no finite number. */
export function publishedHeights(): (property: string) => number {
  const published = getComputedStyle(document.documentElement);
  return (property) => {
    const value = Number.parseFloat(published.getPropertyValue(property));
    return Number.isFinite(value) ? value : 0;
  };
}

/**
 * Publishes the height of the band that stays at the top of the screen as
 * `IDENTITY_HEIGHT_PROPERTY` - `ref`, the identity block, from 761 px up, and the view row under
 * it at every width, the row alone at 760 px and below, where the header scrolls away
 * (`HEADER_SCROLLS_QUERY`) - and the block's own height as `IDENTITY_BLOCK_HEIGHT_PROPERTY`, which
 * the row sticks under, and answers where the page stands under the block, which decides the
 * edge the block draws: `scrolled` once the
 * page has scrolled at all, which draws its lower line, and `condensed` once the block is stuck
 * to the top of the screen, which draws its soft shadow under that line too: the prototype's
 * `#hdr-sticky.stuck`. The block keeps its size stuck or not, the title its 22 px type and the
 * key its row, as the approved picture of the scrolled page draws them (63 px at 1440 px); the
 * properties line under it is not in the block, and scrolls away under it.
 *
 * The block draws its lower line, 1 px in the page's line colour, from the first pixel the page
 * scrolls, so the properties line passes under an edge and not under a cut (R22 of
 * dispatch://INFRA-3940), and its soft shadow once the page has scrolled more than
 * `CONDENSED_AFTER` pixels, as the prototype does. Both hold at the widths where it stays: at
 * 760 px and below it scrolls away with the page (`HEADER_SCROLLS_QUERY`), is never stuck, and
 * draws neither, and both are measured again when the width crosses that line. `restoringTo` is
 * the place the page is about to put the reader back at, in pixels down the document, where it
 * has one (`IssuePage`'s `panelScroll`): the edge is drawn for that place in the commit that
 * restores it, rather than a frame later.
 */
export function useIdentityBlock(
  ref: RefObject<HTMLElement | null>,
  restoringTo?: number
): { condensed: boolean; scrolled: boolean } {
  const [stuck, setStuck] = useState(false);
  const [scrolled, setScrolled] = useState(false);

  // The heights are measured in a layout effect, so the first frame a reader sees already carries
  // them: a row placed against the band on that frame would otherwise be placed against nothing.
  // The view row is the page body's, drawn beside the header, so it is looked for at each reading
  // rather than once, and observed from when it is first found. What it adds to the band is the
  // element of it that stays (`stickyAncestor`), its rule and its inset included.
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
      const stays = narrow.matches ? 0 : block.getBoundingClientRect().height;
      const rowBox = stickyAncestor(row);
      const rowHeight = rowBox === null ? 0 : rowBox.getBoundingClientRect().height;
      const style = document.documentElement.style;
      style.setProperty(IDENTITY_BLOCK_HEIGHT_PROPERTY, `${Math.round(stays)}px`);
      style.setProperty(IDENTITY_HEIGHT_PROPERTY, `${Math.round(stays + rowHeight)}px`);
    };
    sizes.observe(block);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
      document.documentElement.style.removeProperty(IDENTITY_BLOCK_HEIGHT_PROPERTY);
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

  // A page restored past 0 is a page the block draws its line on, and one restored past
  // `CONDENSED_AFTER` its shadow too, at the widths where it stays. The measurement above takes
  // over as soon as the reader scrolls again.
  if (restoringTo === undefined) return { condensed: stuck, scrolled };
  const under = window.matchMedia(HEADER_SCROLLS_QUERY).matches ? 0 : restoringTo;
  return { condensed: under > CONDENSED_AFTER, scrolled: under > 0 };
}

/** The element that stays at the top of the screen for `element`: itself or its nearest
 *  ancestor that is `position: sticky`, or null where none is. */
function stickyAncestor(element: Element | null): Element | null {
  for (let at = element; at !== null; at = at.parentElement) {
    if (getComputedStyle(at).position === "sticky") return at;
  }
  return null;
}
