import { spyOn } from "bun:test";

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

export function layPlanRowsApart(apart: number, rows: number): () => void {
  const real = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("data-testid") === "plan-run") {
      return new DOMRect(0, 0, 600, (rows + 1) * apart + 400);
    }
    if (this.hasAttribute("data-plan-foot")) return new DOMRect(0, 200 + rows * apart, 600, 60);
    const row = this.getAttribute("data-plan-row");
    if (row === null) return real.call(this);
    return new DOMRect(0, 200 + Number(row) * apart, 600, ROW_PX);
  });
  return () => rect.mockRestore();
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
