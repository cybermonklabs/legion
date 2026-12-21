import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { type PageTasks, pageTasks } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);

/** The class of the copy of a cell's block the drawer reads a one-line width from. */
const COPY_CLASS = "proof-cell-line-copy";

/** The custom property the drawer writes a cell's one-line width in, which the page's table rules
 *  read (`styles.css`). */
const CELL_LINE = "--proof-cell-line";

/** The browser's frames, held for a row to run where a browser would: each runs its animation
 *  callbacks before it paints. */
interface Frames {
  /** Runs the animation callbacks asked for so far, as the next frame does before its paint. */
  readonly run: () => void;
  /** How many times the drawer read `cell`'s words, by the copies it read in it. */
  readonly reads: (cell: Element) => number;
  readonly restore: () => void;
}

/** The object on `object`'s prototype chain that owns `name`. A spy restores what it replaced on
 *  the object it was put on, so one put on an object that only inherits `name` leaves an own copy
 *  there, in front of any later spy on the owner. */
function ownerOf<T extends object, K extends keyof T>(object: T, name: K): Pick<T, K> {
  for (let at: object | null = object; at !== null; at = Object.getPrototypeOf(at)) {
    if (Object.hasOwn(at, name)) return at as Pick<T, K>;
  }
  throw new Error(`nothing on the prototype chain owns ${String(name)}`);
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
  const boxes = ownerOf(HTMLTableCellElement.prototype, "getBoundingClientRect");
  const layout = boxes.getBoundingClientRect;
  const box = spyOn(boxes, "getBoundingClientRect").mockImplementation(function (this: Element) {
    if (!(this instanceof HTMLTableCellElement)) return layout.call(this);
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
  });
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

// Outside an Inbox scope the drawer starts once a paint has landed, so only an Inbox body's sliced
// paint gives each cell its width before the frame that first paints it.
for (const preserve of [false, true]) {
  test(`an Inbox body's ${preserve ? "preserving" : "replacing"} paint in slices gives each cell its one-line width before the frame that first paints it, and changes none after`, async () => {
    const held = holdFrames();
    frames = held;
    const markdown = table(150);
    const tree = displayTree(markdown);
    let tasks: PageTasks | undefined = pageTasks(() => {});
    const view = render(
      <Selected generation="1" selected>
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={preserve}
          taskComments={WHOLE_TEXT}
          tree={tree}
        />
      </Selected>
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

/** A result selected in generation `generation`, as the Inbox draws the selected thread. */
function Selected({
  children,
  generation,
  selected,
}: {
  children: ReactNode;
  generation: string;
  selected: boolean;
}): ReactNode {
  return (
    <MemoryRouter>
      <InboxOpenGenerationContext value={generation}>
        <section data-inbox-thread="thread-1">
          <InboxOpenPaintScope threadId={selected ? "thread-1" : undefined}>
            {children}
          </InboxOpenPaintScope>
        </section>
      </InboxOpenGenerationContext>
    </MemoryRouter>
  );
}

/** How far `table` scrolls sideways as a browser lays it out in a column 467 px wide: each cell
 *  as wide as its one-line width, or one character (1em, 16 px) where it carries none, since its
 *  words may break anywhere, and 26 px of padding and border; each column as wide as its widest
 *  cell. */
function widthReach(table: HTMLTableElement): number {
  const columns: number[] = [];
  for (const row of table.querySelectorAll("tr")) {
    for (const [at, cell] of [...row.children].entries()) {
      const line = Number.parseFloat((cell as HTMLElement).style.getPropertyValue(CELL_LINE));
      columns[at] = Math.max(columns[at] ?? 0, (Number.isNaN(line) ? 16 : Math.max(16, line)) + 26);
    }
  }
  return Math.max(0, columns.reduce((sum, width) => sum + width, 0) - 467);
}

/** Gives every table a sideways scroll a browser holds within `widthReach`, clamped at each read
 *  and write and staying clamped when the table widens, and none off the page. Answers the
 *  restore. */
function scrollWithinWidths(): () => void {
  const offsets = new WeakMap<Element, number>();
  const reach = (table: HTMLTableElement): number => (table.isConnected ? widthReach(table) : 0);
  Object.defineProperty(HTMLTableElement.prototype, "scrollLeft", {
    configurable: true,
    get(this: HTMLTableElement): number {
      const offset = Math.min(offsets.get(this) ?? 0, reach(this));
      offsets.set(this, offset);
      return offset;
    },
    set(this: HTMLTableElement, offset: number) {
      offsets.set(this, Math.min(offset, reach(this)));
    },
  });
  return () => {
    Reflect.deleteProperty(HTMLTableElement.prototype, "scrollLeft");
  };
}

/** The completion spec's table: a header of `c1` to `c10` over `rows` rows of `r1c1` to `r1c10`. */
function wideTable(rows: number, columns: number): string {
  const line = (cells: string[]) => `| ${cells.join(" | ")} |`;
  return [
    line(Array.from({ length: columns }, (_, column) => `c${column + 1}`)),
    line(Array.from({ length: columns }, () => "---")),
    ...Array.from({ length: rows }, (_, row) =>
      line(Array.from({ length: columns }, (_, column) => `r${row + 1}c${column + 1}`))
    ),
  ].join("\n");
}

test("a reselected table of more than a batch, which scrolls sideways only once its cells have their one-line widths, shows the reader's offset in every frame in which it can scroll that far", async () => {
  const held = holdFrames();
  frames = held;
  const restoreScroll = scrollWithinWidths();
  const markdown = wideTable(60, 10);
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <Selected generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </Selected>
  );
  const view = render(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    await act(async () => {});
    held.run();
    const table = body.querySelector("table") as HTMLTableElement;
    expect(widthReach(table)).toBeGreaterThan(97);
    table.scrollLeft = 97;
    expect(table.scrollLeft).toBe(97);
    view.rerender(draw("2", false));
    tasks = pageTasks(() => {});
    view.rerender(draw("3", true));
    /** Each frame at which the new table could scroll to the reader's offset and stood elsewhere. */
    const moved: string[] = [];
    let able = 0;
    for (let frame = 1; frame < 400 && body.hasAttribute("data-markdown-pending"); frame += 1) {
      if (!tasks.step()) throw new Error("The page ran out of tasks before the swap was done.");
      await act(async () => {});
      held.run();
      const swapped = [...body.querySelectorAll("table")].find((found) => found !== table);
      if (swapped === undefined || widthReach(swapped) < 97) continue;
      able += 1;
      if (swapped.scrollLeft !== 97) {
        moved.push(
          `frame ${frame}: ${swapped.scrollLeft} px, ${swapped.querySelectorAll("tr").length} rows`
        );
      }
    }
    expect(body).not.toHaveAttribute("data-markdown-pending");
    tasks.restore();
    tasks = undefined;
    expect(able).toBeGreaterThan(0);
    expect(moved).toEqual([]);
    const swapped = body.querySelector("table") as HTMLTableElement;
    expect([swapped === table, swapped.scrollLeft]).toEqual([false, 97]);
  } finally {
    tasks?.restore();
    view.unmount();
    restoreScroll();
  }
});

test("a reselection that redraws a cell with other words gives that cell no copied width until the drawer's frame, and each unchanged cell the width of its counterpart", async () => {
  const held = holdFrames();
  frames = held;
  const before = wideTable(3, 2);
  // The body changes as it is selected again: one cell draws other words than it drew.
  const after = before.replace("| r2c2 |", "| r2c2 changed |");
  const trees = new Map([before, after].map((markdown) => [markdown, displayTree(markdown)]));
  const draw = (markdown: string, generation: string, selected: boolean) => (
    <Selected generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={trees.get(markdown)} />
    </Selected>
  );
  const view = render(draw(before, "1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    await act(async () => {});
    held.run();
    const old = body.querySelector("table") as HTMLTableElement;
    const widthOf = (cell: Element): string =>
      (cell as HTMLElement).style.getPropertyValue(CELL_LINE);
    const oldWidths = Array.from(old.querySelectorAll("td, th"), widthOf);
    expect(oldWidths).not.toContain("");
    view.rerender(draw(before, "2", false));
    tasks = pageTasks(() => {});
    view.rerender(draw(after, "3", true));
    tasks.until(() => body.querySelector("table") !== old);
    // The end of the task that put the new table in, before the frame whose callbacks the drawer
    // reads its cells in.
    const cells = [...(body.querySelector("table") as HTMLTableElement).querySelectorAll("td, th")];
    expect(
      cells.map((cell, at) => [
        cell.textContent,
        widthOf(cell) === oldWidths[at] ? "kept" : widthOf(cell),
      ])
    ).toEqual(
      cells.map((cell) => [cell.textContent, cell.textContent === "r2c2 changed" ? "" : "kept"])
    );
    await act(async () => {});
    held.run();
    const changed = cells.find((cell) => cell.textContent === "r2c2 changed") as Element;
    expect(widthOf(changed)).toBe(oneLineWidth(changed));
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
  } finally {
    tasks?.restore();
    view.unmount();
  }
});
