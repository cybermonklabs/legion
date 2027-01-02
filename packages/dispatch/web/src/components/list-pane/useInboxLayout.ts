/**
 * The Inbox page's two layouts: from 1024 px of window (`INBOX_PHONE_VIEWPORT_QUERY`) the list
 * and the reading pane stand side by side (`columns`), and below it the phone layout draws the
 * list, or an opened item in the list's place (`PhoneReadingView`). The page's own box has the
 * last word: where it cannot hold both (`holdsBothPanes`), as beside a docked side panel, the
 * page draws the phone layout at any window. The drawer is neither: its list is a list of cards
 * at every width.
 *
 * Beside the list, the list column has a width of its own in pixels and the pane takes all the
 * width the list leaves, so a wider window widens the pane, where the item's words are, and
 * leaves no column standing empty. The list starts at `DEFAULT_LIST_WIDTH`, and wherever the
 * reader drags the divider (`PaneDivider`) the list keeps `LIST_MIN_WIDTH` and the pane
 * `PANE_MIN_WIDTH`: the grid holds both in every box from `SPLIT_WIDTH` (`columnTemplate`).
 */

import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import { putTheBoxAt } from "../../features/doc/readers-place";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_TIGHT_HEAD_QUERY,
  useMediaQuery,
} from "../../features/shell/useDialog";
import { useUserPreference } from "../../hooks/userPreference";
import { usePageAddress } from "../../lib/page-address";
import { type SwipeSteps, useSwipeBetweenItems } from "./swipe-between-items";

/** How wide the list column is to begin with: room for a row's title beside its marks. At the
 *  split width the list gives way, so the pane keeps its own minimum. */
export const DEFAULT_LIST_WIDTH = 520;

/** The narrowest the list and the reading pane may be. */
export const LIST_MIN_WIDTH = 320;
export const PANE_MIN_WIDTH = 480;

/** The room the divider between the list and the pane takes, with its grip. */
export const DIVIDER_ROOM = 32;

/** The narrowest box that holds the list beside the reading pane: each at its minimum, and the
 *  divider between them. */
export const SPLIT_WIDTH = LIST_MIN_WIDTH + PANE_MIN_WIDTH + DIVIDER_ROOM;

export const BAR_STEPS_LIST_WIDTH = 420;

/**
 * How this Inbox reads its rows, chosen once for every binding and the layout:
 *
 * - `cards`: the drawer, each row its own card, nothing selected;
 * - `list`: the phone layout with no row open - the keys act on the focused row, and the four
 *   that act inside a row's reading view open it first;
 * - `reading`: the phone layout, a row's reading view in the list's place;
 * - `columns`: from the split width, the reading pane beside the list.
 */
export type InboxMode = "cards" | "columns" | "list" | "reading";

export interface InboxLayout {
  /** The page from the split width: the reading pane beside the list. */
  readonly columns: boolean;
  /** The page below the split width: its one bar, its short rows and its reading view. */
  readonly phonePage: boolean;
  /** The list's width the reader set beside the pane, kept for their browser. */
  readonly listWidth: number;
  readonly setListWidth: (next: number) => void;
  /** The page beside the column at its middle widths, below where the shell docks its sidebar,
   *  where the head is drawn tight: 8 px over the columns (`INBOX_TIGHT_HEAD_QUERY`). */
  readonly tightHead: boolean;
}

/** `width` as a list width the divider may stand at: whole pixels, at least the list's minimum
 *  and at most `widest`; the default for a value that is no number. */
export function clampListWidth(width: number, widest = Number.POSITIVE_INFINITY): number {
  if (!Number.isFinite(width)) return DEFAULT_LIST_WIDTH;
  return Math.min(Math.max(Math.round(width), LIST_MIN_WIDTH), Math.max(LIST_MIN_WIDTH, widest));
}

/** The grid's columns beside the list: the list at the width the reader set, the divider, and
 *  the pane, which takes all that is left. The grid gives the list its width before the pane's
 *  share, so where the window cannot hold both the list gives way down to its minimum while the
 *  pane keeps its own. With nothing open the list takes the whole width. */
export function columnTemplate(listWidth: number, open: boolean): string {
  return open
    ? `minmax(${LIST_MIN_WIDTH}px, ${listWidth}px) auto minmax(${PANE_MIN_WIDTH}px, 1fr)`
    : "minmax(0, 1fr)";
}

/** The list's width the reader set beside the pane, kept for their browser. */
export function useListWidth(): [number, (next: number) => void] {
  return useUserPreference<number>(
    "inbox.list-width",
    (stored) => (stored === null ? DEFAULT_LIST_WIDTH : clampListWidth(Number.parseFloat(stored))),
    (value) => String(value)
  );
}

/** Whether a page's own box `width` px wide holds the list beside the reading pane
 *  (`SPLIT_WIDTH`). The box decides, not the window: beside a docked side panel the page has
 *  less room than the window. Undefined where the box has no width to read: before its first
 *  layout, or in a document that lays nothing out. */
export function holdsBothPanes(width: number | undefined): boolean | undefined {
  return width === undefined || width === 0 ? undefined : width >= SPLIT_WIDTH;
}

/** The width of a page's own box `box` inside its padding, read from its layout now. */
function innerWidth(box: HTMLElement): number {
  const { paddingLeft, paddingRight } = getComputedStyle(box);
  return (
    box.clientWidth - (Number.parseFloat(paddingLeft) || 0) - (Number.parseFloat(paddingRight) || 0)
  );
}

/** The width of a page's own box (`box`) inside its padding, read from its layout and kept as
 *  the box changes size; undefined until the box is there. `holdsBothPanes` reads it. */
export function useBoxWidth(box: HTMLElement | null): number | undefined {
  const [width, setWidth] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const measure = () => setWidth(innerWidth(box));
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [box]);
  return width;
}

/** Whether the Inbox page draws its phone layout: below the split window width, as on a phone,
 *  and at any window where the page's column (`main-content`) cannot hold the list beside the
 *  reading pane, as beside a docked side panel. The column is read again at each new address,
 *  before the page is drawn, so a page never draws with the width of the page before it. The
 *  page's layout and the shell's way of scrolling it (`useInboxFillsViewport`) read this one
 *  answer. */
export function useInboxPhonePage(): boolean {
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const { pathname } = usePageAddress();
  const [narrow, setNarrow] = useState(false);
  useLayoutEffect(() => {
    void pathname;
    const column = document.getElementById("main-content");
    if (column === null) return;
    const measure = () => setNarrow(holdsBothPanes(innerWidth(column)) === false);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(column);
    return () => observer.disconnect();
  }, [pathname]);
  return narrow || phone;
}

/** The layout of an Inbox that draws a reading pane (`pane`, the page) or none (the drawer). */
export function useInboxLayout(pane: boolean): InboxLayout {
  const phone = useInboxPhonePage();
  const middle = useMediaQuery(INBOX_TIGHT_HEAD_QUERY);
  const [listWidth, setListWidth] = useListWidth();
  return {
    columns: pane && !phone,
    listWidth,
    phonePage: pane && phone,
    setListWidth,
    tightHead: pane && !phone && middle,
  };
}

/**
 * Hands search focus to the box in the new layout, or to the visible control that replaces it.
 * Read the focus while the old search box is still mounted. The phone list only draws its search
 * box while search is open.
 */
export function useSearchFocusAcrossLayouts(
  phonePage: boolean,
  search: RefObject<HTMLInputElement | null>,
  phoneSearching: boolean,
  setPhoneSearching: (open: boolean) => void,
  fallbackFocus: (() => HTMLElement | null) | undefined
): void {
  const heldFocus = useRef(false);
  const layoutWas = useRef(phonePage);
  if (layoutWas.current !== phonePage) {
    layoutWas.current = phonePage;
    heldFocus.current = search.current !== null && document.activeElement === search.current;
  }
  useLayoutEffect(() => {
    if (!heldFocus.current) return;
    if (fallbackFocus !== undefined) {
      const stop = fallbackFocus();
      if (stop === null) return;
      heldFocus.current = false;
      stop.focus({ preventScroll: true });
      return;
    }
    if (phonePage && !phoneSearching) {
      setPhoneSearching(true);
      return;
    }
    heldFocus.current = false;
    search.current?.focus();
  });
}

/** The phone layout's opened item: the box around it (`ref`), which a swipe across it is read
 *  on (`useSwipeBetweenItems`), and its steps to the row `delta` away in the order the list draws
 *  them (`steps`), undefined where `has` finds none - what the strip's Previous and Next press and
 *  what a swipe does. The next row opens at its top, not where the reader left this one, since
 *  the pane's scroller (`scroller`) outlives the row. */
export function usePhoneItem(
  has: (delta: 1 | -1) => boolean,
  step: (delta: 1 | -1, event: Event) => void,
  scroller: () => HTMLElement | null
): { readonly ref: (box: HTMLDivElement | null) => void; readonly steps: SwipeSteps } {
  const [item, setItem] = useState<HTMLDivElement | null>(null);
  const stepTo = (delta: 1 | -1): ((event: Event) => void) | undefined =>
    has(delta)
      ? (event) => {
          putTheBoxAt(scroller(), 0);
          step(delta, event);
        }
      : undefined;
  const steps: SwipeSteps = { next: stepTo(1), previous: stepTo(-1) };
  useSwipeBetweenItems(item, steps);
  return { ref: setItem, steps };
}
