import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { KeptSelection } from "./KeptSelection";

const WORDS = { a: "Alpha words", b: "Beta words", c: "Gamma words" } as const;
type Row = keyof typeof WORDS;
type End = readonly [Row | "outside", number];

interface Change {
  readonly focuses?: Row;
  readonly folds?: Row;
  readonly hides?: Row;
  readonly order: readonly Row[];
  readonly selectionStays?: boolean;
}

let told = 0;
const tell = (): void => {
  told += 1;
};

function Rows({ focuses, folds, hides, order, selectionStays = false }: Change): ReactNode {
  useLayoutEffect(() => {
    if (!selectionStays) document.getSelection()?.removeAllRanges();
    if (focuses !== undefined) screen.getByRole("button", { name: `Open ${focuses}` }).focus();
    told = 0;
  });
  return (
    <ul>
      {order.map((row) => (
        <li
          hidden={row === folds}
          key={row}
          style={row === hides ? { display: "none" } : undefined}
        >
          <span data-testid={row}>{WORDS[row]}</span>
          <button aria-label={`Open ${row}`} type="button" />
        </li>
      ))}
    </ul>
  );
}

function listed(change: Change): ReactNode {
  return (
    <>
      <p data-testid="outside">Words outside</p>
      <KeptSelection within="li">
        <Rows {...change} />
      </KeptSelection>
    </>
  );
}

function pageSelection(): Selection {
  const selection = document.getSelection();
  if (selection === null) throw new Error("this document has no selection");
  return selection;
}

function wordsOf(row: End[0]): Node {
  const words = screen.getByTestId(row).firstChild;
  if (words === null) throw new Error(`${row} has no words`);
  return words;
}

function selectThen(anchor: End, focus: End, change: Change): void {
  const page = render(listed({ order: ["a", "b", "c"] }));
  pageSelection().setBaseAndExtent(wordsOf(anchor[0]), anchor[1], wordsOf(focus[0]), focus[1]);
  page.rerender(listed(change));
}

beforeEach(() => document.addEventListener("selectionchange", tell));

afterEach(() => {
  document.removeEventListener("selectionchange", tell);
  document.getSelection()?.removeAllRanges();
  cleanup();
});

test.each<[string, End, End, readonly Row[]]>([
  ["in one row", ["a", 0], ["a", 5], ["b", "c", "a"]],
  ["upwards in one row", ["a", 5], ["a", 0], ["b", "c", "a"]],
  ["over two rows that stay together", ["a", 6], ["b", 4], ["c", "a", "b"]],
  ["upwards over two rows that stay together", ["b", 4], ["a", 6], ["c", "a", "b"]],
])("words selected %s come back when the rows move", (_what, anchor, focus, order) => {
  selectThen(anchor, focus, { order });
  const { anchorNode, anchorOffset, focusNode, focusOffset } = pageSelection();
  expect(anchorNode).toBe(wordsOf(anchor[0]));
  expect(focusNode).toBe(wordsOf(focus[0]));
  expect([anchorOffset, focusOffset]).toEqual([anchor[1], focus[1]]);
});

test.each<[string, End, End, Change]>([
  ["the first of two rows goes below a third", ["a", 6], ["b", 4], { order: ["b", "c", "a"] }],
  ["a third row comes between two", ["a", 6], ["b", 4], { order: ["a", "c", "b"] }],
  ["a third row comes between two, upwards", ["b", 4], ["a", 6], { order: ["a", "c", "b"] }],
  ["two rows change places", ["a", 6], ["b", 4], { order: ["b", "a", "c"] }],
  ["their row is hidden now", ["a", 0], ["a", 5], { hides: "a", order: ["b", "c", "a"] }],
  [
    "the row of their start is hidden now",
    ["a", 6],
    ["b", 4],
    { hides: "a", order: ["c", "a", "b"] },
  ],
  [
    "the row of their end is hidden now",
    ["a", 6],
    ["b", 4],
    { hides: "b", order: ["c", "a", "b"] },
  ],
  ["the focus has moved", ["a", 0], ["a", 5], { focuses: "b", order: ["b", "c", "a"] }],
])(
  "selected words stay unselected, and the page is told, when %s",
  (_what, anchor, focus, change) => {
    selectThen(anchor, focus, change);
    expect(pageSelection().rangeCount).toBe(0);
    expect(told).toBe(1);
  }
);

test("words in a row that is folded now stay unselected, and the page is told, in a browser without checkVisibility", () => {
  const known = Object.getOwnPropertyDescriptor(Element.prototype, "checkVisibility");
  if (known === undefined) throw new Error("this document has no checkVisibility to take away");
  Object.defineProperty(Element.prototype, "checkVisibility", { ...known, value: undefined });
  try {
    selectThen(["a", 0], ["a", 5], { folds: "a", order: ["b", "c", "a"] });
  } finally {
    Object.defineProperty(Element.prototype, "checkVisibility", known);
  }
  expect(pageSelection().rangeCount).toBe(0);
  expect(told).toBe(1);
});

test("words that stay selected when another row moves are not selected again, and the page is not told", () => {
  const select = spyOn(pageSelection(), "setBaseAndExtent");
  try {
    selectThen(["a", 5], ["a", 0], { order: ["a", "c", "b"], selectionStays: true });
    expect(select, "the one call is the test's own, in selectThen").toHaveBeenCalledTimes(1);
  } finally {
    select.mockRestore();
  }
  expect(pageSelection().toString()).toBe("Alpha");
  expect(told).toBe(0);
});

test("words selected from outside the list are left to the browser", () => {
  selectThen(["outside", 0], ["a", 5], { order: ["a", "c", "b"] });
  expect(pageSelection().rangeCount).toBe(0);
});

test("a second passage selected beside the first is left to the browser", () => {
  const page = render(listed({ order: ["a", "b", "c"] }));
  const selection = pageSelection();
  selection.setBaseAndExtent(wordsOf("a"), 0, wordsOf("a"), 5);
  Object.defineProperty(selection, "rangeCount", { configurable: true, value: 2 });
  try {
    page.rerender(listed({ order: ["b", "c", "a"] }));
  } finally {
    Reflect.deleteProperty(selection, "rangeCount");
  }
  expect(selection.rangeCount).toBe(0);
});
