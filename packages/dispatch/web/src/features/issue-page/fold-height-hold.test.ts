import { afterEach, beforeEach, expect, test } from "bun:test";

import { holdRowsToCome } from "./drawn-in-slices";
import { foldHeightHold } from "./fold-height-hold";

/**
 * The outline's height through a fold while rows below are still to come (`fold-height-hold.ts`),
 * and the rule that lets it go: once the drawn rows reach it, and where the whole outline ends
 * shorter, at the reader's next scroll or act and never before, so no letting-go moves a row in
 * view without an act.
 *
 * happy-dom lays nothing out and observes no size, so the outline is laid out by hand: its rows
 * stand from its top down as far as `drawn` says, the outline is as tall as they are or as its
 * `min-height`, and it is the whole document under a window 600 px tall that stands at its end.
 * The size observers are called by hand at each frame (`frame`), which also clamps the window to
 * the document as the browser does when the document gets shorter: a window pulled up moves every
 * row in view.
 */

/** The window's height, and where the outline's top stands in the document. */
const WINDOW_PX = 600;
const TOP_PX = 100;

/** The outline laid out by hand, its size observers, and the window at the end of the document. */
interface ByHand {
  readonly outline: HTMLElement;
  readonly rows: HTMLElement;
  /** How tall the drawn rows stand. */
  drawn: number;
  /** The window's scroll, which a shorter document pulls up. */
  scrollY: number;
  /** Runs one frame: each size observer of the rows is called, then the window is clamped to the
   *  document. Answers by how much the window was pulled up, which every row in view moved by. */
  readonly frame: () => number;
}

let byHand: ByHand;
let restore: () => void;
/** Who holds the rows still to come, as the slices do while rows are held back. */
const slices = {};

/** The outline's height as laid out: its rows', or its `min-height` where that is taller. */
function heightOf(outline: HTMLElement, drawn: number): number {
  return Math.max(drawn, Number.parseFloat(outline.style.minHeight || "0"));
}

beforeEach(() => {
  const observing = new Map<ResizeObserver, ResizeObserverCallback>();
  const targets = new Map<ResizeObserver, Set<Element>>();
  const Real = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.#callback = callback;
    }
    observe(target: Element) {
      const self = this as unknown as ResizeObserver;
      observing.set(self, this.#callback);
      targets.set(self, (targets.get(self) ?? new Set()).add(target));
    }
    unobserve(target: Element) {
      targets.get(this as unknown as ResizeObserver)?.delete(target);
    }
    disconnect() {
      observing.delete(this as unknown as ResizeObserver);
      targets.delete(this as unknown as ResizeObserver);
    }
  } as unknown as typeof ResizeObserver;
  restore = () => {
    globalThis.ResizeObserver = Real;
  };

  const outline = document.createElement("div");
  const rows = document.createElement("div");
  outline.append(rows);
  document.body.append(outline);
  const box = (top: number, height: number) =>
    ({
      bottom: top + height,
      height,
      left: 0,
      right: 390,
      top,
      width: 390,
      x: 0,
      y: top,
    }) as DOMRect;
  const state: ByHand = {
    drawn: 1_000,
    frame: () => {
      for (const [observer, callback] of [...observing]) {
        if (targets.get(observer)?.has(rows) === true) callback([], observer);
      }
      const end = Math.max(0, TOP_PX + heightOf(outline, state.drawn) - WINDOW_PX);
      const pulled = Math.max(0, state.scrollY - end);
      state.scrollY -= pulled;
      return pulled;
    },
    outline,
    rows,
    scrollY: 0,
  };
  Object.defineProperty(outline, "getBoundingClientRect", {
    value: () => box(TOP_PX - state.scrollY, heightOf(outline, state.drawn)),
  });
  Object.defineProperty(rows, "getBoundingClientRect", {
    value: () => box(TOP_PX - state.scrollY, state.drawn),
  });
  // The window at the end of the drawn outline.
  state.scrollY = TOP_PX + state.drawn - WINDOW_PX;
  byHand = state;
});

afterEach(() => {
  holdRowsToCome(slices, false);
  byHand.outline.remove();
  restore();
});

test("a fold while rows below are still to come keeps the outline's height, and the next slice moves no row", () => {
  holdRowsToCome(slices, true);
  const hold = foldHeightHold(byHand.outline, byHand.rows);
  hold.fold();
  // The fold takes 161 px of rows out.
  byHand.drawn -= 161;
  expect(byHand.frame(), "the fold pulled the window up").toBe(0);
  expect(byHand.outline.style.minHeight).toBe("1000px");
  // The next slice draws a row 341 px tall under the folded row.
  byHand.drawn += 341;
  expect(byHand.frame(), "the next slice moved the window").toBe(0);
  hold.stop();
});

test("the held height is let go once the drawn rows reach it, and not before", () => {
  holdRowsToCome(slices, true);
  const hold = foldHeightHold(byHand.outline, byHand.rows);
  hold.fold();
  byHand.drawn -= 161;
  byHand.frame();
  byHand.drawn += 100;
  byHand.frame();
  expect(byHand.outline.style.minHeight, "let go before the rows reached it").toBe("1000px");
  byHand.drawn += 61;
  expect(byHand.frame()).toBe(0);
  expect(byHand.outline.style.minHeight, "held on after the rows reached it").toBe("");
  hold.stop();
});

for (const [act, type] of [
  ["a press, at its end", "pointerup"],
  ["a key", "keydown"],
  ["a scroll of the wheel", "wheel"],
  ["a touch, at its end", "touchend"],
] as const) {
  test(`where the whole outline ends shorter, the space under its last row stays past the load's end, the window at the end, until the reader's next act: ${act}`, () => {
    holdRowsToCome(slices, true);
    const hold = foldHeightHold(byHand.outline, byHand.rows);
    hold.fold();
    byHand.drawn -= 161;
    byHand.frame();
    // The last rows come, and the outline ends 61 px short of the height held.
    byHand.drawn += 100;
    holdRowsToCome(slices, false);
    expect(byHand.frame(), "the load's end pulled the window up").toBe(0);
    expect(byHand.outline.style.minHeight, "let go at the load's end").toBe("1000px");
    expect(byHand.frame(), "a frame after the load's end pulled the window up").toBe(0);
    // A press's start lets nothing go: the rows under it stay where they are until it ends.
    window.dispatchEvent(new Event("pointerdown"));
    expect(byHand.frame(), "a press's start pulled the window up").toBe(0);
    window.dispatchEvent(new Event(type));
    expect(byHand.outline.style.minHeight, `${type} let nothing go`).toBe("");
    expect(byHand.frame(), "the reader's act let the 61 px go").toBe(61);
    hold.stop();
  });
}

test("a fold once every row is drawn holds nothing", () => {
  const hold = foldHeightHold(byHand.outline, byHand.rows);
  hold.fold();
  expect(byHand.outline.style.minHeight).toBe("");
  byHand.drawn -= 161;
  expect(byHand.frame(), "the fold is the reader's act, which pulls the window up").toBe(161);
  hold.stop();
});
