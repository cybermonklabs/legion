import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { type PageTasks, pageTasks } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);

/** The custom property a body's cell carries its one-line width in (`drawCellLineWidths`). */
const CELL_LINE = "--proof-cell-line";

/** The class of the copy of a cell's block the drawer reads a one-line width from. */
const COPY_CLASS = "proof-cell-line-copy";

/** The browser's frames, held for a row to run where a browser would: each runs its animation
 *  callbacks before it paints. */
interface Frames {
  /** Runs the animation callbacks asked for so far, as the next frame does before its paint. */
  readonly run: () => void;
  /** How many times the drawer read `cell`'s words, by the copies it read in it. */
  readonly reads: (cell: Element) => number;
  readonly restore: () => void;
}

/**
 * Holds the page's animation frames, and gives what happy-dom lays out as nothing the sizes a
 * browser gives: each cell on the page a box, and each copy the drawer reads the width of its
 * words on one line, 8 px a character.
 */
function holdFrames(): Frames {
  const callbacks = new Map<number, FrameRequestCallback>();
  const reads = new Map<Element, number>();
  let last = 0;
  const request = spyOn(globalThis, "requestAnimationFrame").mockImplementation((callback) => {
    last += 1;
    callbacks.set(last, callback);
    return last;
  });
  const cancel = spyOn(globalThis, "cancelAnimationFrame").mockImplementation((handle) => {
    callbacks.delete(handle);
  });
  const computed = window.getComputedStyle.bind(window);
  const style = spyOn(globalThis, "getComputedStyle").mockImplementation((element, pseudo) => {
    if (!element.classList.contains(COPY_CLASS)) return computed(element, pseudo);
    const cell = element.closest("td, th");
    if (cell !== null) reads.set(cell, (reads.get(cell) ?? 0) + 1);
    return { width: `${(element.textContent?.length ?? 0) * 8}px` } as CSSStyleDeclaration;
  });
  const box = spyOn(HTMLTableCellElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLTableCellElement) {
      const width = this.isConnected ? 100 : 0;
      return {
        bottom: 20,
        height: 20,
        left: 0,
        right: width,
        top: 0,
        width,
        x: 0,
        y: 0,
      } as DOMRect;
    }
  );
  return {
    reads: (cell) => reads.get(cell) ?? 0,
    restore: () => {
      request.mockRestore();
      cancel.mockRestore();
      style.mockRestore();
      box.mockRestore();
    },
    run: () => {
      const due = [...callbacks.values()];
      callbacks.clear();
      for (const callback of due) callback(performance.now());
    },
  };
}

let frames: Frames | undefined;
afterEach(() => {
  frames?.restore();
  frames = undefined;
});

/** A table whose rows' words differ in length, so each cell has a one-line width of its own. */
function table(rows: number): string {
  return [
    "| Number | Words |",
    "|---|---|",
    ...Array.from({ length: rows }, (_, row) => `| ${row} | ${"x".repeat(1 + (row % 40))} |`),
  ].join("\n");
}

/** What the drawer measures for `cell`: the widest of its blocks' words on one line. */
function oneLineWidth(cell: Element): string {
  return `${Math.max(0, ...Array.from(cell.children, (block) => (block.textContent?.length ?? 0) * 8))}px`;
}

/**
 * Watches every cell of `body` at each frame's paint. A frame comes after the task that ran
 * before it and that task's microtasks, which deliver the page's mutation records, and runs its
 * animation callbacks before it paints, as a browser's does. Answers the faults: a cell painted
 * with no one-line width, or one whose width changed after it was painted, which moves cells
 * already painted.
 */
function watchCellPaints(
  body: HTMLElement,
  held: Frames
): { painted: () => Promise<void>; faults: string[] } {
  /** Each cell's width at the last frame that painted it. */
  const shown = new WeakMap<Element, string>();
  const faults: string[] = [];
  let frame = 0;
  return {
    faults,
    painted: async () => {
      await act(async () => {});
      held.run();
      frame += 1;
      let unwidthed = 0;
      let moved = 0;
      const cells = body.querySelectorAll<HTMLElement>("td, th");
      for (const cell of cells) {
        const width = cell.style.getPropertyValue(CELL_LINE);
        const before = shown.get(cell);
        if (before === undefined && width === "") unwidthed += 1;
        if (before !== undefined && before !== width) moved += 1;
        shown.set(cell, width);
      }
      if (unwidthed > 0)
        faults.push(`frame ${frame}: ${unwidthed} of ${cells.length} cells painted with no width`);
      if (moved > 0) faults.push(`frame ${frame}: ${moved} painted cells changed width`);
    },
  };
}

for (const preserve of [false, true]) {
  test(`a ${preserve ? "preserving" : "replacing"} paint in slices gives each cell its one-line width before the frame that first paints it, and changes none after`, async () => {
    const held = holdFrames();
    frames = held;
    const markdown = table(150);
    const tree = displayTree(markdown);
    let tasks: PageTasks | undefined = pageTasks(() => {});
    const view = render(
      <MemoryRouter>
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={preserve}
          taskComments={WHOLE_TEXT}
          tree={tree}
        />
      </MemoryRouter>
    );
    try {
      const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
      const watch = watchCellPaints(body, held);
      await watch.painted();
      for (let turn = 0; turn < 400 && body.hasAttribute("data-markdown-pending"); turn += 1) {
        if (!tasks.step()) throw new Error("The page ran out of tasks before the paint was done.");
        await watch.painted();
      }
      expect(body).not.toHaveAttribute("data-markdown-pending");
      tasks.restore();
      tasks = undefined;
      const cells = [...body.querySelectorAll("td, th")];
      expect(cells.length).toBe(2 * 151);
      expect(watch.faults).toEqual([]);
      // What the drawer measures is its own: the width of each cell's words on one line.
      expect(
        cells.filter(
          (cell) => (cell as HTMLElement).style.getPropertyValue(CELL_LINE) !== oneLineWidth(cell)
        ).length
      ).toBe(0);
      // A table filled over several tasks costs no more reads than one drawn whole.
      const reads = cells.map((cell) => held.reads(cell));
      expect({ cells: cells.length, reads: reads.reduce((sum, count) => sum + count, 0) }).toEqual({
        cells: 2 * 151,
        reads: 2 * 151,
      });
    } finally {
      tasks?.restore();
      view.unmount();
    }
  });
}

test("a body attached whole gives each cell its one-line width before its first paint", async () => {
  frames = holdFrames();
  const markdown = table(3);
  const view = render(
    <MemoryRouter>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={displayTree(markdown)} />
    </MemoryRouter>
  );
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    expect(body).not.toHaveAttribute("data-markdown-pending");
    const watch = watchCellPaints(body, frames);
    await watch.painted();
    expect(body.querySelectorAll("td, th").length).toBe(8);
    expect(watch.faults).toEqual([]);
  } finally {
    view.unmount();
  }
});
