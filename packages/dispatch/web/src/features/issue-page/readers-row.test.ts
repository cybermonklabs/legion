import { expect, spyOn, test } from "bun:test";

import { cleanUpInOrder, htmlBoxes } from "./outline-fixtures";
import { holdReadersRow, readersRow } from "./readers-row";

/** Each row's height, the height of a row a slice draws above the reader's row too. */
const ROW = 100;

// At load the page puts the focus on the outline's first row, on screen at the page's top. What
// stands above the outline can still change height before a slice of rows ends - a header line
// drawn once its read answers - and that moves the whole tree, the focused row with it. The
// slices' hold answers the rows a slice drew above the reader's row, which move that row inside
// the tree, and no more: the browser's own scroll anchoring leaves a page at its top, and the
// tree's keeper corrects only what the rows above account for (`keepTheReadersRow`). happy-dom
// lays nothing out, so the tree stands `above` px down the page, less the page's scroll, each row
// ROW px tall under the one before it.
for (const [title, grown, drawnAbove, scrolledTo, rowTop] of [
  [
    "content above the outline that grows under its focused first row leaves the page at its top",
    132,
    false,
    0,
    274,
  ],
  [
    "a row a slice draws above the focused row moves the page by that row's height",
    0,
    true,
    ROW,
    142,
  ],
  [
    "a row drawn above the focused row while content above the outline grows moves the page by the row alone",
    132,
    true,
    ROW,
    274,
  ],
] as const) {
  test(title, () => {
    const tree = document.body.appendChild(document.createElement("div"));
    const row = tree.appendChild(document.createElement("div"));
    row.setAttribute("data-node-row", "");
    row.tabIndex = 0;
    let above = 142;
    let offset = 0;
    const boxes = htmlBoxes(function (this: HTMLElement) {
      const top = above - offset;
      if (this === tree) return new DOMRect(0, top, 800, ROW * tree.children.length);
      const index = [...tree.children].indexOf(this);
      return index < 0 ? new DOMRect() : new DOMRect(0, top + ROW * index, 800, ROW);
    });
    const scrolled = spyOn(window, "scrollBy").mockImplementation(((_x: number, y: number) => {
      offset += y;
    }) as typeof window.scrollBy);
    const port = Object.getOwnPropertyDescriptor(document.documentElement, "clientHeight");
    try {
      Object.defineProperty(document.documentElement, "clientHeight", {
        configurable: true,
        value: 900,
      });
      row.focus();
      expect(document.activeElement, "the first row took no focus").toBe(row);
      expect(tree.firstElementChild, "the focused row is not the tree's first").toBe(row);
      const reader = readersRow(tree);
      expect(reader?.row, "the focused row on screen was not read as the reader's").toBe(row);
      above += grown;
      if (drawnAbove) tree.prepend(document.createElement("div"));
      holdReadersRow(tree, reader);
      expect(offset, "the hold moved the page by other than the rows drawn above").toBe(scrolledTo);
      expect(row.getBoundingClientRect().top, "the focused row stands elsewhere").toBe(rowTop);
    } finally {
      cleanUpInOrder(
        () => tree.remove(),
        () => boxes.mockRestore(),
        () => scrolled.mockRestore(),
        () => {
          if (port === undefined) Reflect.deleteProperty(document.documentElement, "clientHeight");
          else Object.defineProperty(document.documentElement, "clientHeight", port);
        }
      );
    }
  });
}
