import { expect, test } from "bun:test";

import { thePageLeftItThere } from "../../lib/readers-offset";
import { isInMarginView, scrollMarginTo } from "./useCardHold";

const MARGIN_TOP = 80;
const MARGIN_HEIGHT = 500;
const MARGIN_CONTENT = 3_000;

function marginColumn(): HTMLElement {
  let scrolled = 0;
  const container = document.createElement("div");
  Object.defineProperty(container, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, MARGIN_CONTENT - MARGIN_HEIGHT));
    },
  });
  container.getBoundingClientRect = () =>
    ({
      bottom: MARGIN_TOP + MARGIN_HEIGHT,
      height: MARGIN_HEIGHT,
      top: MARGIN_TOP,
    }) as DOMRect;
  return container;
}

function cardAt(below: number, height: number): DOMRect {
  return {
    bottom: MARGIN_TOP + below + height,
    height,
    top: MARGIN_TOP + below,
  } as DOMRect;
}

test("the margin's own placement of a card says the page made it, and a reader's scroll does not", () => {
  const container = marginColumn();

  scrollMarginTo(container, cardAt(900, 120), container.getBoundingClientRect());

  expect(container.scrollTop).toBe(900);
  expect(thePageLeftItThere(container)).toBe(true);

  container.scrollTop = 1_200;

  expect(thePageLeftItThere(container)).toBe(false);
});

test("a card placed with padding above it starts that far below the top of the margin", () => {
  const container = marginColumn();
  container.scrollTop = 300;

  scrollMarginTo(container, cardAt(200, 120), container.getBoundingClientRect(), 40);

  expect(container.scrollTop).toBe(460);
  expect(thePageLeftItThere(container)).toBe(true);
  expect(isInMarginView(cardAt(40, 120), container.getBoundingClientRect())).toBe(true);
});
