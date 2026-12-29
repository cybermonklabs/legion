import { spyOn } from "bun:test";

import { thePageLeftItThere } from "../lib/readers-offset";

const ROW_PX = 100;

export function layRowsOut(rowSelector: string, first: number): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const row = this.matches(`input[type="checkbox"], [role="checkbox"], ${rowSelector}`)
      ? this.closest(rowSelector)
      : null;
    if (row === null) return real.call(this);
    const index = [...document.querySelectorAll(rowSelector)].indexOf(row);
    return new DOMRect(0, (index - first) * ROW_PX, 200, ROW_PX);
  });
  return () => rect.mockRestore();
}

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
    return row?.querySelector('input[type="checkbox"], [role="checkbox"]') ?? null;
  });
  return () => point.mockRestore();
}

export interface FocusMove {
  readonly options: FocusOptions | undefined;
  readonly target: HTMLElement;
}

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

const COLUMN_SHOWS_PX = 600;
const COLUMN_HOLDS_PX = 3_000;
const COLUMN_WIDE_PX = 800;
const IN_COLUMN_PX = 40;

export const IN_VIEW_AT = 100;
export const BELOW_VIEW_AT = 1_200;
export const CUT_BY_EDGE_AT = 580;

export const COLUMN_PLACES = [
  ["below the view", BELOW_VIEW_AT],
  ["in view", IN_VIEW_AT],
] as const;

export interface Landing {
  readonly recorded: boolean;
  readonly scrolled: boolean;
  readonly shown: boolean;
}

export function landingFrom(at: number): Landing {
  const below = at === BELOW_VIEW_AT;
  return { recorded: below, scrolled: below, shown: true };
}

export interface LaidOutColumn {
  readonly landing: (element: Element) => Landing;
  readonly restore: () => void;
}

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
