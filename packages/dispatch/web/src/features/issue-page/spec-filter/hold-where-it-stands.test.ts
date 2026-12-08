import { expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { installResizeObserver } from "../../../__tests__/scroll-box";
import { holdWhereItStands } from "./hold-where-it-stands";

// The address's row and group have separate hold refs. Either can finish first: anchoring stays
// off until both have ended, then returns to the value before the first, not the second's none.
test("overlapping holds restore anchoring after both end, in either order", () => {
  const page = document.documentElement.style;
  const before = page.overflowAnchor;
  const item = document.createElement("div");
  const first: { current: AbortController | undefined } = { current: undefined };
  const second: { current: AbortController | undefined } = { current: undefined };
  try {
    for (const newerFirst of [true, false]) {
      for (const initial of ["", "auto", "none"]) {
        page.overflowAnchor = initial;
        holdWhereItStands(item, first);
        holdWhereItStands(item, second);
        expect(page.overflowAnchor).toBe("none");
        const [early, late] = newerFirst ? [second, first] : [first, second];
        early.current?.abort();
        expect(page.overflowAnchor, "one hold still runs").toBe("none");
        late.current?.abort();
        expect(page.overflowAnchor, "both holds ended").toBe(initial);
      }
    }
  } finally {
    first.current?.abort();
    second.current?.abort();
    page.overflowAnchor = before;
  }
});

/** A held item on a page happy-dom does not lay out: the item, focused, with its top at `top`
 *  px, which `window.scrollBy` moves as the browser's scroll does; the page's size observer,
 *  which no case calls, so the page's size never changes; and the scrolls the page was asked for
 *  (`scrolledBy`). `restore` gives each back. */
function heldItemPage() {
  const sizes = installResizeObserver();
  const item = document.createElement("div");
  item.tabIndex = -1;
  document.body.append(item);
  const at = { top: 200 };
  // On Element, which owns the method (docs/testing/a-dispatch-unit-test-runs-in-random-order.md).
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this === item ? new DOMRect(0, at.top, 600, 48) : new DOMRect();
  });
  const scrolls = spyOn(window, "scrollBy").mockImplementation(
    (_x?: number | ScrollToOptions, y?: number) => {
      if (typeof y === "number") at.top -= y;
    }
  );
  const held: { current: AbortController | undefined } = { current: undefined };
  // What the case writes above the item, which it takes away again.
  const written: HTMLElement[] = [];
  return {
    at,
    held,
    item,
    restore: () => {
      held.current?.abort();
      for (const element of written) element.remove();
      item.remove();
      scrolls.mockRestore();
      boxes.mockRestore();
      sizes.restore();
    },
    // Each call's dy: the hold scrolls the page by (0, dy) (`readers-place.ts`'s moveTheScroll).
    scrolledBy: (): unknown[] => scrolls.mock.calls.map((call): unknown => call[1]),
    /** Another session's change above the item, which moves it `by` px down the page: an
     *  element added above it, and no change of the page's size reported, as a statement added
     *  above the item and one as tall deleted below it leave the page as tall as it was. */
    writeAbove: (by: number) => {
      const statement = document.createElement("p");
      written.push(statement);
      document.body.prepend(statement);
      at.top += by;
    },
  };
}

// Open case 2b of dispatch://INFRA-6968's design part 3.3: another session's one write adds a
// statement above the held one and deletes one as tall below it, so the page keeps its size and
// no resize is seen. The change of what stands above the item moves the page by as far as the
// item moved, so it stands where it stood, and the hold goes on.
test("a change above the held item that leaves the page's size as it was scrolls the page as far as the item moved", async () => {
  const page = heldItemPage();
  try {
    page.item.focus();
    holdWhereItStands(page.item, page.held);
    page.writeAbove(40);
    await waitFor(() => expect(page.scrolledBy(), "the hold moved no page").toEqual([40]));
    expect(page.at.top, "the item does not stand where it stood").toBe(200);
    expect(page.held.current?.signal.aborted, "the change ended the hold").toBe(false);
  } finally {
    page.restore();
  }
});

// Decision 645: a focus that left the held item by no act of the reader's - the item drawn again,
// another session's change - is not given back, and the page does not move for it. The change
// after it ends the hold, which scrolls nothing, and the page's anchoring is the browser's again.
test("a change above a held item whose focus has gone scrolls nothing and ends the hold", async () => {
  const anchoring = document.documentElement.style.overflowAnchor;
  const page = heldItemPage();
  try {
    page.item.focus();
    holdWhereItStands(page.item, page.held);
    page.item.blur();
    page.writeAbove(40);
    await waitFor(() =>
      expect(page.held.current?.signal.aborted, "the hold outlived the focus").toBe(true)
    );
    expect(page.scrolledBy(), "the hold moved the page for a focus the item lost").toEqual([]);
    expect(document.activeElement, "the hold gave the focus back").toBe(document.body);
    expect(document.documentElement.style.overflowAnchor, "the hold kept anchoring off").toBe(
      anchoring
    );
  } finally {
    page.restore();
  }
});
