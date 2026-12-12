import { type RefObject, useEffect, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { moveTheBox, whereTheReaderIs } from "../doc/readers-place";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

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

/**
 * How far below the band the row that holds the page's columns stands right now, on the document
 * element: the Contents pane, and from 1280 px the sidebar, stick under the band in that row
 * (`contents-frame.tsx`, `IssueOutlinePage.tsx`), and each is as tall as the window less the band
 * and less this, so its foot stands at the window's foot at every scroll of the page. What stands
 * between the band and the row - the header's properties line, the view row and, from 761 to
 * 1279 px, the folded sidebar - scrolls away under the band: at the page's top the columns stand
 * that much lower and are that much shorter, and as the page scrolls they grow, until the row's
 * top reaches the band, where they are stuck at their full height and this is 0 px. Unset while
 * no identity block is drawn or no such row is.
 */
export const COLUMNS_DROP_PROPERTY = "--issue-columns-drop";

/** The mark the row of the page's columns carries (`IssueOutlinePage.tsx`), by which the band's
 *  hook finds it, as it finds the filter row by `FILTER_ROW_ATTRIBUTE`. */
export const COLUMNS_ROW_ATTRIBUTE = "data-issue-columns";

/** How far the page has to have scrolled before the identity block draws its soft shadow under
 *  its lower line, in CSS pixels: the prototype's own `scrollY > 40` for `#hdr-sticky.stuck`. */
export const CONDENSED_AFTER = 40;

/**
 * How tall the identity block is drawn whole, on the document element: the room the block keeps
 * in the page's flow while it draws its slim band (`IssueHeader.tsx`), so the page under it
 * stands where it stood under the whole block. Unset while no identity block is drawn.
 */
const WHOLE_HEIGHT_PROPERTY = "--issue-identity-whole";

/** The attribute the tree row of the identity block carries (`IssueIdentityRow.tsx`), in both
 *  of the block's shapes: what the tree draws only while the block is whole - the project, the
 *  ancestors with the parent's title, and the fold of the ones between - so a change of it
 *  while the block draws its slim band, which draws none of it, is read as a change of what the
 *  block holds (`useIdentityBlock`). */
export const WHOLE_TREE_ATTRIBUTE = "data-whole-tree";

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

/**
 * Publishes the height of the band that stays at the top of the screen as
 * `IDENTITY_HEIGHT_PROPERTY` - `ref`, the identity block, from 761 px up, and the filter row at
 * 760 px and below, where the header scrolls away (`HEADER_SCROLLS_QUERY`) - and answers where
 * the page stands under the block, which decides the edge the block draws: `scrolled` once the
 * page has scrolled at all, which draws its lower line, and `condensed` once the block is stuck
 * to the top of the screen, which draws its soft shadow under that line too: the prototype's
 * `#hdr-sticky.stuck`. The header then draws its slim band (`IssueHeader.tsx`) where `slim` says
 * so; its changed height is published by the resize observer. The properties line is outside the
 * block and scrolls away under it.
 *
 * While the block draws its slim band it keeps its whole height in the page's flow: the header's
 * box around it takes `WHOLE_HEIGHT_PROPERTY` as its least height. A block that shrank in the
 * flow would move the page under it, and the browser's scroll anchoring would scroll the page
 * back by as much. A page left less than that far past `CONDENSED_AFTER` would then stand above
 * that line again, where the block draws whole and moves the page down, and the block would turn
 * slim and whole without end. The whole height is read off the block whenever it is drawn whole,
 * so it is in place before the commit that turns the block slim. While the block is slim nothing
 * on the screen shows that height, so the block is drawn whole for one commit the browser never
 * paints, with `slim` false while it is measured: right after the commit that turns it slim,
 * since the whole block React drew before that may not be the one for this width, as when the
 * window widens past 760 px with the page scrolled; when its width changes; when what it holds
 * changes; and when the page's typeface arrives, which changes how the whole block's words wrap
 * and nothing the slim band holds. What the whole block draws and the slim band does not is the
 * tree's project, ancestors and fold, which the tree row names in `WHOLE_TREE_ATTRIBUTE` in both
 * shapes, so their change while the block is slim, as the ancestors' read landing, is read with
 * the rest. The title's words stand in the slim band too, cut, and so do the block's other rows -
 * the closed line, the agents that follow the issue, a refusal under the title - so a change of
 * any of them changes what the slim band holds. The state line the block holds at 760 px and
 * below is drawn only where the block is never slim, and its mount or its removal is itself a
 * change of what the block holds.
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
 *
 * It also publishes `COLUMNS_DROP_PROPERTY` before the first paint, on window resize and whenever
 * the band, filter row or columns' parent changes size. The parent reports changes above the row,
 * including opening the folded sidebar. A page scroll measures the row only before it sticks or
 * after scrolling back above its sticking point. The value is written only when it changes.
 *
 * The property changes only the two columns' heights, not the row's top or the band's height.
 * Neither column decides the parent's height: the body is at least `min-h-dvh`, and the columns
 * are at most that tall. Thus the write cannot resize an observed box or change the page's scroll.
 */
export function useIdentityBlock(
  ref: RefObject<HTMLElement | null>,
  restoringTo?: number
): { condensed: boolean; scrolled: boolean; slim: boolean } {
  const [stuck, setStuck] = useState(false);
  const [scrolled, setScrolled] = useState(false);
  // Whether the block is drawn whole for one commit to be measured where it would draw its slim
  // band: the layout effect below measures it and draws the band again before the browser paints.
  const [measuring, setMeasuring] = useState(false);
  // A page restored past 0 is a page the block draws its line on, and one restored past
  // `CONDENSED_AFTER` its shadow too, at the widths where it stays. The measurement below takes
  // over as soon as the reader scrolls again.
  const restored =
    restoringTo === undefined
      ? undefined
      : window.matchMedia(HEADER_SCROLLS_QUERY).matches
        ? 0
        : restoringTo;
  const condensed = restored === undefined ? stuck : restored > CONDENSED_AFTER;
  const slim = condensed && !measuring;
  // What the last commit drew, read by the observers below, which run between commits: the slim
  // band or the whole block, whether that commit drew the band again after a measurement, and the
  // width of the block its whole height was last read at.
  const drawn = useRef({ afterMeasuring: false, slim, wholeWidth: Number.NaN });
  // The observer of what the block holds, which each commit that turns the block slim or whole
  // empties of the records that commit made.
  const holds = useRef<MutationObserver | null>(null);

  // The height is measured in a layout effect, so the first frame a reader sees already carries
  // it: a row placed against it on that frame would otherwise be placed against nothing. The
  // filter row is the page body's, drawn beside the header, so it is looked for at each reading
  // rather than once, and observed from when it is first found. So is the row of the page's
  // columns, and the element that holds it is observed.
  useLayoutEffect(() => {
    const block = ref.current;
    if (block === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const sizes = new ResizeObserver(() => publish(false));
    const published = document.documentElement.style;
    let watched: Element | null = null;
    let holder: Element | null = null;
    // The band's height as last published, the columns' drop as last written (undefined while
    // unset), and the page's scroll from which the row's top stands at the band or above it, so
    // that the columns are stuck, as the last reading of the row found them.
    let band = 0;
    let drop: number | undefined;
    let stuckFrom = Number.POSITIVE_INFINITY;
    // The frame a measurement of the whole block waits for, or 0 while none waits.
    let frame = 0;
    const placeColumns = () => {
      const columns = document.querySelector(`[${COLUMNS_ROW_ATTRIBUTE}]`);
      const parent = columns?.parentElement ?? null;
      if (parent !== holder) {
        if (holder !== null) sizes.unobserve(holder);
        if (parent !== null) sizes.observe(parent);
        holder = parent;
      }
      const below = columns === null ? undefined : columns.getBoundingClientRect().top - band;
      // This offset locates the sticky columns in page geometry; it records no reader's place.
      stuckFrom = below === undefined ? Number.POSITIVE_INFINITY : window.scrollY + below;
      const next = below === undefined ? undefined : Math.max(0, below);
      if (next === drop) return;
      drop = next;
      if (next === undefined) published.removeProperty(COLUMNS_DROP_PROPERTY);
      else published.setProperty(COLUMNS_DROP_PROPERTY, `${next}px`);
    };
    // `box` is the block's own: drawn whole, its height is the whole height. Drawn slim, a change
    // of its width changes the height it draws whole, which is measured again: at once where the
    // browser has not laid out the frame yet (`now`), as on a resize, and otherwise in the next
    // frame, since a block drawn whole inside the resize observer's callback resizes boxes that
    // observer watches, which the browser reports only in the next frame, with an error.
    const keepWhole = (box: DOMRect, now: boolean) => {
      if (!drawn.current.slim) {
        drawn.current.wholeWidth = publishWholeHeight(box);
        return;
      }
      if (box.width === drawn.current.wholeWidth) return;
      if (now) {
        flushSync(() => setMeasuring(true));
      } else if (frame === 0) {
        frame = requestAnimationFrame(() => {
          frame = 0;
          publish(true);
        });
      }
    };
    const publish = (now: boolean) => {
      const row = document.querySelector(`[${FILTER_ROW_ATTRIBUTE}]`);
      if (row !== watched) {
        if (watched !== null) sizes.unobserve(watched);
        if (row !== null) sizes.observe(row);
        watched = row;
      }
      const stays = narrow.matches ? stickyAncestor(row) : block;
      const box = stays?.getBoundingClientRect();
      band = box === undefined ? 0 : Math.round(box.height);
      published.setProperty(IDENTITY_HEIGHT_PROPERTY, `${band}px`);
      if (box !== undefined && stays === block) keepWhole(box, now);
      placeColumns();
    };
    // Once stuck, the columns keep their full height until the page scrolls back above the
    // sticking point. Read the scroll offset, but not the row's box, throughout that stretch.
    const followScroll = () => {
      // This offset tests the columns' sticking point, not a reader's place in a document.
      if (drop === 0 && window.scrollY >= stuckFrom) return;
      placeColumns();
    };
    const resized = () => publish(true);
    const narrowed = () => publish(false);
    // While the band is slim, a change the whole block would draw and the band does not is
    // measured before the browser paints it. A change of what the block holds is read in the
    // microtask after the commit that drew it: text, elements and `WHOLE_TREE_ATTRIBUTE` are
    // watched, not the classes the band's change of shape sets, and each commit that changes its
    // shape empties the observer of its own records (the layout effect below). The page's
    // typeface arriving changes how the whole block's words wrap and nothing the band holds, so
    // it is read from the document's fonts (`loadingdone`).
    const measureIfSlim = () => {
      if (drawn.current.slim) flushSync(() => setMeasuring(true));
    };
    const holdings = new MutationObserver(measureIfSlim);
    holdings.observe(block, {
      attributeFilter: [WHOLE_TREE_ATTRIBUTE],
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    holds.current = holdings;
    sizes.observe(block);
    narrow.addEventListener("change", narrowed);
    document.fonts?.addEventListener("loadingdone", measureIfSlim);
    window.addEventListener("resize", resized);
    window.addEventListener("scroll", followScroll, { passive: true });
    publish(false);
    return () => {
      sizes.disconnect();
      holdings.disconnect();
      holds.current = null;
      cancelAnimationFrame(frame);
      narrow.removeEventListener("change", narrowed);
      document.fonts?.removeEventListener("loadingdone", measureIfSlim);
      window.removeEventListener("resize", resized);
      window.removeEventListener("scroll", followScroll);
      published.removeProperty(IDENTITY_HEIGHT_PROPERTY);
      published.removeProperty(COLUMNS_DROP_PROPERTY);
      published.removeProperty(WHOLE_HEIGHT_PROPERTY);
    };
  }, [ref]);

  // Right after a commit that turns the block slim, the block is drawn whole for one more commit
  // and measured, and the band is drawn again: React runs the three commits before the browser
  // paints, so the room the painted band keeps in the flow is the height just measured. The band
  // drawn again after a measurement starts no measurement of its own. Each commit that changes
  // the block's shape empties the observer of what the block holds of the records it made, so a
  // change of shape is not read as a change of what the block holds.
  useLayoutEffect(() => {
    drawn.current.slim = slim;
    holds.current?.takeRecords();
    if (measuring) {
      const block = ref.current;
      if (block !== null) {
        drawn.current.wholeWidth = publishWholeHeight(block.getBoundingClientRect());
      }
      drawn.current.afterMeasuring = true;
      setMeasuring(false);
      return;
    }
    if (slim && !drawn.current.afterMeasuring) setMeasuring(true);
    drawn.current.afterMeasuring = false;
  }, [measuring, ref, slim]);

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

  return { condensed, scrolled: restored === undefined ? scrolled : restored > 0, slim };
}

/** Publishes the identity block's whole height off `box`, the block's box while it is drawn
 *  whole, as `WHOLE_HEIGHT_PROPERTY`, and gives the width it was read at. */
function publishWholeHeight(box: DOMRect): number {
  document.documentElement.style.setProperty(WHOLE_HEIGHT_PROPERTY, `${box.height}px`);
  return box.width;
}

/** The element that stays at the top of the screen for `element`: itself or its nearest
 *  ancestor that is `position: sticky`, or null where none is. */
function stickyAncestor(element: Element | null): Element | null {
  for (let at = element; at !== null; at = at.parentElement) {
    if (getComputedStyle(at).position === "sticky") return at;
  }
  return null;
}
