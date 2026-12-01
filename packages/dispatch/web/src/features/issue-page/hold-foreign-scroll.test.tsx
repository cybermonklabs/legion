import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { act } from "@testing-library/react";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KEY, node } from "./decisions-filter/decisions-fixtures";
import { landOnRow } from "./IssueTree";
import type { TreeNode } from "./issue-tree";
import { framesByHand } from "./outline-fixtures";
import {
  BAND_PX,
  drawOutline,
  idsOf,
  type LayoutByHand,
  layoutByHand,
  outlineRow,
  ROW_PX,
  SCREEN_PX,
  type TasksByHand,
  tasksByHand,
} from "./slices-fixtures";
import { focusedRow } from "./slots/stage-fixtures";

/**
 * The outline's hold on the row it lands on (`IssueTree.tsx`'s `holdOnScreen`) ends at a scroll of
 * the window the page did not make, and holds on through the page's own. Part P's row "the header
 * holds its list and its limits at every width" scrolls the window to the top once the header is
 * drawn, as a script; at 390 px the opening had landed on the question that waits on the reader,
 * the rest of the outline, drawn after the question's screen, grew the page in the frame after,
 * and the hold scrolled the header out of sight again (Jobs hdrp- and hdrt-: 5 failures in 105
 * runs at the part's head, none in 105 at part T's). A landing must still hold while the outline
 * arrives, through the page's own scrolls: the slices' anchoring, the landing's guard and the
 * hold's own.
 *
 * happy-dom lays nothing out and observes no size, so the page is laid out by hand
 * (`layoutByHand`: rows 100 px tall in a window 600 px tall under a header's band 60 px tall, a
 * row grown by as much as `grown` says), the size observers are called by hand once the page grows
 * (`sizesByHand`), and the browser's `scroll` event, which comes in the frame after any scroll of
 * the window, is sent by hand where the case says the browser sends it.
 *
 * At the part's head before the change the first case fails: the hold brings the question back
 * after the script's scroll. The control `jobs/hold-control-foreign.patch`, a hold that reads no
 * scroll, fails it the same way; the control `jobs/hold-control-own.patch`, which takes every
 * scroll for one the page did not make, fails the second and the third.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** How much taller than `ROW_PX` each row is laid out, by its node's id. */
const grown = new Map<string, number>();
/** Every stand-in a case made, put back after it. */
let restores: (() => void)[] = [];
let layout: LayoutByHand;
let tasks: TasksByHand;
let sizes: SizesByHand;
/** Runs every frame asked for and not run yet (`framesByHand`). */
let runFrames: () => Promise<void>;
beforeEach(() => {
  grown.clear();
  sizes = sizesByHand();
  layout = layoutByHand({
    band: true,
    height: (element) => ROW_PX + (grown.get((element as HTMLElement).dataset.nodeId ?? "") ?? 0),
  });
  tasks = tasksByHand();
  const frames = framesByHand();
  runFrames = () => frames.run();
  restores = [sizes.restore, layout.restore, tasks.restore, frames.restore];
});
afterEach(() => {
  for (const restore of restores.reverse()) restore();
});

/** The size observers by hand (`sizesByHand`). */
interface SizesByHand {
  /** Calls the observers observing `target`, as the browser does once its size changes. */
  readonly resized: (target: Element) => Promise<void>;
  readonly restore: () => void;
}

/** Stands in for the browser's size observers, since happy-dom observes no size: each observer
 *  still observing is held with what it observes, and `resized` calls by hand the ones observing
 *  `target`. `restore` puts the real one back. */
function sizesByHand(): SizesByHand {
  const observing = new Map<
    object,
    { readonly callback: ResizeObserverCallback; readonly targets: Set<Element> }
  >();
  const RealResizeObserver = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    readonly #callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.#callback = callback;
    }
    observe(target: Element) {
      const held = observing.get(this) ?? { callback: this.#callback, targets: new Set() };
      held.targets.add(target);
      observing.set(this, held);
    }
    unobserve(target: Element) {
      observing.get(this)?.targets.delete(target);
    }
    disconnect() {
      observing.delete(this);
    }
  } as unknown as typeof ResizeObserver;
  return {
    resized: (target) =>
      act(async () => {
        for (const [observer, { callback, targets }] of [...observing]) {
          if (targets.has(target)) callback([], observer as ResizeObserver);
        }
      }),
    restore: () => {
      globalThis.ResizeObserver = RealResizeObserver;
    },
  };
}

/** The browser telling the page that the window has scrolled, in the frame after the scroll. */
function scrollTold(): void {
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
}

/** Forty comments, `c00` to `c39`, with an open question that waits on the reader, `q30`, in
 *  place of the 31st. */
function issueAsking(): TreeNode {
  return node({
    children: idsOf(40).map((id) =>
      id === "c30"
        ? node({
            id: "q30",
            question: true,
            state: "open",
            text: "Which width does the header condense at?",
            type: "ask",
            waiting: true,
          })
        : node({ id, text: `The comment ${id}.`, type: "comment" })
    ),
    id: KEY,
    type: "issue",
  });
}

/** Whether `top`, a row's top in the window, has the row whole on screen under the band. */
function onScreen(top: number | undefined): boolean {
  return top !== undefined && top >= BAND_PX && top + ROW_PX <= SCREEN_PX;
}

test("a script's scroll of the window after the landing ends the hold: the page's growth after it scrolls nothing", async () => {
  const outline = drawOutline({ root: issueAsking() });
  const { container } = outline.view;
  try {
    await runFrames();
    expect(focusedRow(), "the page opened on no question").toBe("q30");
    expect(layout.scrolled(), "the landing brought the question on screen with no scroll").not.toBe(
      0
    );
    // A script scrolls the window to the top, as part P's row does once the header is drawn, and
    // the browser tells it in the frame after.
    layout.scrollTo(0);
    scrollTold();
    const scrolled = layout.scrolls.length;
    // The page grows above the question, as the rest of the outline arriving does.
    grown.set("c29", 600);
    await sizes.resized(document.body);
    expect(
      layout.scrolls.slice(scrolled),
      "the page's growth after the script's scroll scrolled the window"
    ).toEqual([]);
    expect(layout.scrolled(), "the window left the top the script put it at").toBe(0);
    expect(focusedRow(), "the growth moved the focus").toBe("q30");
    expect(outlineRow(container, "q30"), "the question left the page").not.toBeNull();
  } finally {
    outline.view.unmount();
  }
});

test("the slices' anchoring and the hold's own scrolls keep the hold: the page's growth after each still brings the question back", async () => {
  const outline = drawOutline({ root: issueAsking() });
  const { container } = outline.view;
  const questionTop = () => layout.topOf(outlineRow(container, "q30"));
  try {
    await runFrames();
    expect(focusedRow(), "the page opened on no question").toBe("q30");
    // The slices draw the rows above the question's screen, and their anchoring scrolls the
    // window by as much, so the question stands where it stood.
    const landed = questionTop();
    const beforeSlices = layout.scrolls.length;
    await tasks.runAll();
    await runFrames();
    expect(outlineRow(container, "c00"), "the slices left the outline's first row").not.toBeNull();
    expect(
      layout.scrolls.slice(beforeSlices).some((by) => by > 0),
      "the slices drew the rows above the question with no anchoring scroll"
    ).toBe(true);
    expect(questionTop(), "the rows drawn above the question moved it").toBe(landed);
    scrollTold();
    // The page grows above the question: the hold brings it back on screen.
    grown.set("c29", 600);
    const beforeGrowth = layout.scrolls.length;
    await sizes.resized(document.body);
    expect(
      layout.scrolls.slice(beforeGrowth),
      "the page's growth after the slices' anchoring left the question off screen: the hold ended at the page's own scroll"
    ).not.toEqual([]);
    expect(onScreen(questionTop()), `the question stands at ${questionTop()} px`).toBe(true);
    // The hold's own scroll is told too, and the page grows again: the hold still brings it back.
    scrollTold();
    grown.set("c28", 600);
    const beforeAgain = layout.scrolls.length;
    await sizes.resized(document.body);
    expect(
      layout.scrolls.slice(beforeAgain),
      "the page's growth after the hold's own scroll left the question off screen: the hold ended at it"
    ).not.toEqual([]);
    expect(onScreen(questionTop()), `the question stands at ${questionTop()} px`).toBe(true);
    expect(focusedRow(), "the growth moved the focus").toBe("q30");
  } finally {
    outline.view.unmount();
  }
});

test("the landing's guard's scroll, told once the hold has begun, keeps the hold", async () => {
  // Nine rows above the one the page lands on, which stands 900 px down the page, below the
  // window.
  const rows = [...idsOf(9, "s"), "landed"].map((id) => {
    const row = document.createElement("div");
    row.dataset.nodeRow = "";
    row.dataset.nodeId = id;
    row.tabIndex = -1;
    document.body.append(row);
    return row;
  });
  const row = rows.at(-1);
  if (row === undefined) throw new Error("no row to land on");
  const held: { current: AbortController | undefined } = { current: undefined };
  try {
    landOnRow(row, held);
    expect(onScreen(layout.topOf(row)), "the landing left the row off screen").toBe(true);
    // A commit later in the landing's task grows a row above it, and the landing's guard brings
    // it back once the task's commits are done.
    grown.set("s00", 48);
    const beforeGuard = layout.scrolls.length;
    await act(async () => {
      await Promise.resolve();
    });
    expect(layout.scrolls.slice(beforeGuard), "the landing's guard did not scroll").toEqual([48]);
    await runFrames();
    expect(document.activeElement, "the landing's frame gave the row no focus").toBe(row);
    // The browser tells the guard's scroll once the hold has begun, and the page then grows.
    scrollTold();
    grown.set("s01", 300);
    const beforeGrowth = layout.scrolls.length;
    await sizes.resized(document.body);
    expect(
      layout.scrolls.slice(beforeGrowth),
      "the page's growth after the guard's scroll left the row off screen: the hold ended at it"
    ).not.toEqual([]);
    expect(onScreen(layout.topOf(row)), `the row stands at ${layout.topOf(row)} px`).toBe(true);
  } finally {
    held.current?.abort();
    for (const one of rows) one.remove();
  }
});
