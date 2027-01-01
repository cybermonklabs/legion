/**
 * The two layouts of a list beside its reading pane, on the Inbox page and in an issue's
 * Threads: the list and the pane stand side by side (`columns`) where the window is at least
 * 1024 px wide (`INBOX_PHONE_VIEWPORT_QUERY`) and the box they share holds the list's and the
 * pane's least widths with the divider between them (`SPLIT_BOX_WIDTH`); elsewhere the phone
 * layout draws the list, or an opened item in the list's place (`PhoneReadingView`). The drawer
 * is neither: its list is a list of cards at every width.
 *
 * Beside the list, the list column has a width of its own in pixels and the pane takes all the
 * width the list leaves, so a wider window widens the pane, where the item's words are, and
 * leaves no column standing empty. The list starts at `DEFAULT_LIST_WIDTH`, and wherever the
 * reader drags the divider (`PaneDivider`) the list keeps `LIST_MIN_WIDTH` and the pane
 * `PANE_MIN_WIDTH`: the grid holds both at every width from the split (`columnTemplate`).
 */

import { type RefObject, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";

import { putTheBoxAt } from "../../features/doc/readers-place";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_TIGHT_HEAD_QUERY,
  useMediaQuery,
} from "../../features/shell/useDialog";
import { useUserPreference } from "../../features/shell/userPreference";
import { type SwipeSteps, useSwipeBetweenItems } from "./swipe-between-items";

/** How wide the list column is to begin with: room for a row's title beside its marks. At the
 *  split width the list gives way, so the pane keeps its own minimum. */
export const DEFAULT_LIST_WIDTH = 520;

/** The narrowest the list and the reading pane may be. */
export const LIST_MIN_WIDTH = 320;
export const PANE_MIN_WIDTH = 480;

const DIVIDER_ROOM = 32;

export const SPLIT_BOX_WIDTH = LIST_MIN_WIDTH + DIVIDER_ROOM + PANE_MIN_WIDTH;

export function useSplit(box: HTMLElement | null): boolean {
  const wide = !useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const [width, setWidth] = useState<number>();
  useLayoutEffect(() => {
    if (box === null) {
      setWidth(undefined);
      return;
    }
    const measure = () => setWidth(box.clientWidth === 0 ? undefined : box.clientWidth);
    measure();
    if (typeof ResizeObserver !== "function") return;
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [box]);
  return wide && (width === undefined || width >= SPLIT_BOX_WIDTH);
}

let pageSplit: boolean | undefined;
const pageSplitWatchers = new Set<() => void>();

function setPageSplit(split: boolean | undefined): void {
  pageSplit = split;
  for (const watcher of pageSplitWatchers) watcher();
}

function watchPageSplit(watcher: () => void): () => void {
  pageSplitWatchers.add(watcher);
  return () => pageSplitWatchers.delete(watcher);
}

export function useInboxPageSplit(): boolean | undefined {
  return useSyncExternalStore(
    watchPageSplit,
    () => pageSplit,
    () => undefined
  );
}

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

/** The layout of an Inbox that draws a reading pane (`pane`, the page) or none (the drawer). */
export function useInboxLayout(pane: boolean, region: RefObject<HTMLElement | null>): InboxLayout {
  const [box, setBox] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const parent = region.current?.parentElement;
    if (parent != null && parent !== box) setBox(parent);
  });
  const split = useSplit(box);
  useLayoutEffect(() => {
    if (!pane) return;
    setPageSplit(split);
    return () => setPageSplit(undefined);
  }, [pane, split]);
  const middle = useMediaQuery(INBOX_TIGHT_HEAD_QUERY);
  const [listWidth, setListWidth] = useListWidth();
  return {
    columns: pane && split,
    listWidth,
    phonePage: pane && !split,
    setListWidth,
    tightHead: pane && split && middle,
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
