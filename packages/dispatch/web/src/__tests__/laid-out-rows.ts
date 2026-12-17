/**
 * Rows laid down the window, a reading column laid out at its top, and the moves a page makes over
 * them: the focus it asks for and the scroll it asks for. A case of the selection bar's hand-off
 * where the row the reader marked last cannot take the focus (`useLastMarkedPlace`) - a press took
 * that row away, or no row is marked - reads what the reader can see and whether anything
 * scrolled, and so does a focus moved to a control in the Inbox's reading column. happy-dom lays
 * nothing out and scrolls nothing, so a case says here where each row stands and reads each move
 * here.
 */

import { spyOn } from "bun:test";

import { thePageLeftItThere } from "../features/doc/readers-offset";

/** How tall each row `layRowsOut` lays down is drawn. */
const ROW_PX = 100;

/** Lays each row `rowSelector` names, and the checkbox in it, down the window, `ROW_PX` a row,
 *  with the row at `first` in the page's order at the window's top, as a reader deep in a list
 *  sees it. A row and its checkbox are drawn where the row stands now, so the checkbox of a row
 *  that moves up into a place that went is drawn there. The selection bar's hand-off reads a
 *  row's own box for the space it takes in the list, where a press is still taking it away. Every
 *  other element keeps happy-dom's own box, in which every element reads as in sight. Answers the
 *  function that gives happy-dom its own boxes back. */
export function layRowsOut(rowSelector: string, first: number): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const row = this.matches(`input[type="checkbox"], ${rowSelector}`)
      ? this.closest(rowSelector)
      : null;
    if (row === null) return real.call(this);
    const index = [...document.querySelectorAll(rowSelector)].indexOf(row);
    return new DOMRect(0, (index - first) * ROW_PX, 200, ROW_PX);
  });
  return () => rect.mockRestore();
}

/** Lays rows out as `layRowsOut` does, and moves them by each vertical `window.scrollBy`, which
 *  the page asks for as (0, dy) through readers-place.ts's `moveTheBox`. `scrolls` gives each
 *  call's arguments as a plain array; `restore` restores the scroll method, then the row boxes. */
export function layRowsOutWithScroll(
  rowSelector: string,
  initialFirst: number
): { restore: () => void; scrolls: () => unknown[][] } {
  let first = initialFirst;
  let laidOut = layRowsOut(rowSelector, first);
  const scroll = spyOn(window, "scrollBy").mockImplementation(
    (_x?: number | ScrollToOptions, y?: number) => {
      first += (y ?? 0) / ROW_PX;
      laidOut();
      laidOut = layRowsOut(rowSelector, first);
    }
  );
  return {
    restore: () => {
      scroll.mockRestore();
      laidOut();
    },
    scrolls: () => scroll.mock.calls.map((call): unknown[] => [...call]),
  };
}

/** Draws `chrome` over the window's top `px`, as a list's sticky head is drawn over the rows that
 *  scroll under it, for `document.elementFromPoint`, which happy-dom answers with no element. A
 *  point above `px` names `chrome`; when `below` is given, a point at or past `below.at` names
 *  `below.element` (so a hit-test outside a clipping box's bottom edge fails to hit a row). Any
 *  other point names the checkbox that `layRowsOut`, given the same `rowSelector` and `first`,
 *  lays there, else no element. Answers the function that gives happy-dom its own answer back. */
export function drawOver(
  chrome: Element,
  px: number,
  rowSelector: string,
  first: number,
  below?: { readonly at: number; readonly element: Element }
): () => void {
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) => {
    if (y < px) return chrome;
    if (below !== undefined && y >= below.at) return below.element;
    const row = document.querySelectorAll(rowSelector)[first + Math.floor(y / ROW_PX)];
    return row?.querySelector('input[type="checkbox"]') ?? null;
  });
  return () => point.mockRestore();
}

/** One focus the page asked for: the element, and the options it asked with. */
export interface FocusMove {
  readonly options: FocusOptions | undefined;
  readonly target: HTMLElement;
}

/** Every focus the page asks for from now on, with the options it asks with, and every element
 *  it scrolls into view, until `restore`. A focus is made as asked; a scroll is only noted. */
export function watchMoves(): {
  focused: FocusMove[];
  restore: () => void;
  scrolled: Element[];
} {
  const realFocus = HTMLElement.prototype.focus;
  const focused: FocusMove[] = [];
  const scrolled: Element[] = [];
  const focus = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    focused.push({ options, target: this });
    realFocus.call(this, options);
  });
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element
  ) {
    scrolled.push(this);
  });
  return {
    focused,
    restore: () => {
      focus.mockRestore();
      scroll.mockRestore();
    },
    scrolled,
  };
}

/** What the column `layOutColumn` lays out shows, how much it holds, how wide it is, and how tall
 *  each element inside it is drawn. */
const COLUMN_SHOWS_PX = 600;
const COLUMN_HOLDS_PX = 3_000;
const COLUMN_WIDE_PX = 800;
const IN_COLUMN_PX = 40;

/** Where `layOutColumn` draws what its column holds: in the column's view, below it, where a
 *  control the reader scrolled away from stands, or across its foot, cut by the column's edge. */
export const IN_VIEW_AT = 100;
export const BELOW_VIEW_AT = 1_200;
export const CUT_BY_EDGE_AT = 580;

/** The two places a focus move lands from, named for a row's title (`landingFrom`). */
export const COLUMN_PLACES = [
  ["below the view", BELOW_VIEW_AT],
  ["in view", IN_VIEW_AT],
] as const;

/** What a column `layOutColumn` laid out reads of a focus move's landing. */
export interface Landing {
  /** Whether a scroll was written and the page's own record says the page left the column where
   *  it stands (`thePageLeftItThere`): what an Inbox open's watch reads as no scroll of the
   *  reader's. A bare write of the column's `scrollTop` leaves no such record. */
  readonly recorded: boolean;
  /** Whether any scroll of the column or of the window has been written since the layout. */
  readonly scrolled: boolean;
  /** Whether the element lies wholly in what the column shows now. */
  readonly shown: boolean;
}

/** The landing a focus move to a control drawn at `at` in the column must leave: from below the
 *  view, the control wholly in view by a scroll the page wrote and recorded as its own; from in
 *  view, nothing written. */
export function landingFrom(at: number): Landing {
  const below = at === BELOW_VIEW_AT;
  return { recorded: below, scrolled: below, shown: true };
}

/** A column `layOutColumn` laid out. */
export interface LaidOutColumn {
  readonly landing: (element: Element) => Landing;
  readonly restore: () => void;
}

/**
 * Lays `column` out as the Inbox's reading column, which happy-dom does not: a box at the
 * window's top that scrolls down, showing 600 px of the 3,000 px it holds, in which every element
 * is drawn 40 px tall at `at` px down what the column holds, moved up by the column's
 * `scrollTop`, which stops at both ends of the scroll. Every write of the column's scroll and
 * every scroll of the window or into view is noted (`landing`), and while it lasts the page's
 * placing port is the window's height, as `watchScrolls` gives it (`scroll-box.ts`). happy-dom's
 * own focus scrolls nothing, so a focus move that leaves an element drawn below the view in view
 * did so by a scroll the page wrote. It also stands in for `watchMoves`' own scroll into view,
 * which only notes the call.
 */
export function layOutColumn(column: HTMLElement, at: number): LaidOutColumn {
  let top = 0;
  let written = false;
  const write = (): void => {
    written = true;
  };
  const overflow = column.style.overflowY;
  column.style.overflowY = "auto";
  Object.defineProperties(column, {
    clientHeight: { configurable: true, get: () => COLUMN_SHOWS_PX },
    clientWidth: { configurable: true, get: () => COLUMN_WIDE_PX },
    scrollHeight: { configurable: true, get: () => COLUMN_HOLDS_PX },
    scrollLeft: { configurable: true, get: () => 0, set: write },
    scrollTop: {
      configurable: true,
      get: () => top,
      set: (value: number) => {
        write();
        top = Math.min(Math.max(value, 0), COLUMN_HOLDS_PX - COLUMN_SHOWS_PX);
      },
    },
  });
  const real = Element.prototype.getBoundingClientRect;
  const spies = [
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      if (this === column) return new DOMRect(0, 0, COLUMN_WIDE_PX, COLUMN_SHOWS_PX);
      if (column.contains(this)) return new DOMRect(16, at - top, 200, IN_COLUMN_PX);
      return real.call(this);
    }),
    spyOn(Element.prototype, "scrollIntoView").mockImplementation(write),
    spyOn(window, "scrollBy").mockImplementation(write),
    spyOn(window, "scrollTo").mockImplementation(write),
  ];
  const root = document.documentElement;
  const port = Object.getOwnPropertyDescriptor(root, "clientHeight");
  Object.defineProperty(root, "clientHeight", {
    configurable: true,
    get: () => window.innerHeight,
  });
  return {
    restore: () => {
      for (const spy of spies) spy.mockRestore();
      for (const name of [
        "clientHeight",
        "clientWidth",
        "scrollHeight",
        "scrollLeft",
        "scrollTop",
      ]) {
        Reflect.deleteProperty(column, name);
      }
      column.style.overflowY = overflow;
      if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
      else Object.defineProperty(root, "clientHeight", port);
    },
    landing: (element) => {
      const drawn = element.getBoundingClientRect();
      return {
        recorded: written && thePageLeftItThere(column),
        scrolled: written,
        shown: drawn.top >= 0 && drawn.bottom <= COLUMN_SHOWS_PX,
      };
    },
  };
}
