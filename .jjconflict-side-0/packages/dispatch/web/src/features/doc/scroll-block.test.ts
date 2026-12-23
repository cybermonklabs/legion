import { expect, mock, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { waitFor } from "@testing-library/react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { cancelBlockScroll, scrollBlockToTop, scrollElementToTop } from "./scroll-block";

const CONTAINER_TOP = 100;

/** A scrolling container whose top edge is at `CONTAINER_TOP`, holding one block whose top edge
 * is `below` pixels under it. happy-dom lays nothing out, so both boxes are the ones stated. */
function containerHolding(blockId: string, below: number) {
  const container = document.createElement("div");
  container.getBoundingClientRect = () => ({ top: CONTAINER_TOP }) as DOMRect;
  const block = document.createElement("section");
  block.setAttribute("data-block-id", blockId);
  block.getBoundingClientRect = () => ({ top: CONTAINER_TOP + below }) as DOMRect;
  container.append(block);
  return container;
}

test("the block the reader chose is scrolled to the top of its container", () => {
  const container = containerHolding("b-1", 240);
  container.scrollTop = 60;

  expect(scrollBlockToTop("b-1", container)).toBe(true);
  expect(container.scrollTop).toBe(300);
});

test("a block the container does not hold answers false and scrolls nothing", () => {
  const container = containerHolding("b-1", 240);
  container.scrollTop = 60;

  expect(scrollBlockToTop("b-2", container)).toBe(false);
  expect(container.scrollTop).toBe(60);
});

test("a container already showing the block at its top is not moved", () => {
  const container = containerHolding("b-1", 0);
  container.scrollTop = 420;

  expect(scrollBlockToTop("b-1", container)).toBe(true);
  expect(container.scrollTop).toBe(420);
});

test("a block id a CSS selector would read as syntax is found by its own name", () => {
  const container = containerHolding("ship it.now", 120);
  container.scrollTop = 0;

  expect(scrollBlockToTop("ship it.now", container)).toBe(true);
  expect(container.scrollTop).toBe(120);
});

// A box that keeps a band at its top for something drawn over it - the phone reading view's strip
// - says so with `scroll-padding-top`, and a block scrolled to its top lands under that band, as
// the browser's own `scrollIntoView` lands it. The container is in the page, where its style is
// computed.
test("a block scrolled to the top of a container with a top scroll padding stands under it", () => {
  const container = containerHolding("b-1", 240);
  container.style.scrollPaddingTop = "44px";
  document.body.append(container);
  try {
    container.scrollTop = 60;
    expect(getComputedStyle(container).scrollPaddingTop).toBe("44px");

    expect(scrollBlockToTop("b-1", container)).toBe(true);
    expect(container.scrollTop).toBe(256);
  } finally {
    cancelBlockScroll();
    container.remove();
  }
});

// happy-dom lays nothing out, so each box is the one stated: the block's own lies far below its
// fold, where the browser would lay out the hidden content it holds.
test("a block a fold hides is scrolled to its fold's top, and its own box is never read", () => {
  const container = document.createElement("div");
  container.getBoundingClientRect = () => ({ top: CONTAINER_TOP }) as DOMRect;
  container.scrollTop = 60;
  const hidden = document.createElement("ul");
  hidden.setAttribute(OUTLINE_HIDDEN_ATTR, "");
  hidden.setAttribute("hidden", "until-found");
  hidden.getBoundingClientRect = () => ({ top: CONTAINER_TOP + 240 }) as DOMRect;
  const block = document.createElement("li");
  block.setAttribute("data-block-id", "inside");
  const blockBox = mock(() => ({ top: CONTAINER_TOP + 900 }) as DOMRect);
  block.getBoundingClientRect = blockBox;
  hidden.append(block);
  container.append(hidden);

  scrollElementToTop(block, container);

  expect(container.scrollTop).toBe(300);
  expect(blockBox).not.toHaveBeenCalled();
});

// The skip's re-run watches the document drawn in the column, so a card, a picture or a font
// drawing above the block the reader skipped to, which pushes it down, puts it back at the top:
// with no drawn root to watch and no diagram to wait on there would be no re-run at all.
// happy-dom lays nothing out, so the column's overflow and sizes, and where the document and the
// block stand in it, are stated here.
test("a block the reader skipped to is put back at the top when the document drawn above it grows", async () => {
  const sizes = installResizeObserver();
  let grown = 0;
  const container = document.createElement("div");
  container.style.overflowY = "auto";
  Object.defineProperty(container, "scrollHeight", { configurable: true, get: () => 4_000 });
  Object.defineProperty(container, "clientHeight", { configurable: true, get: () => 400 });
  container.getBoundingClientRect = () => ({ height: 400, top: CONTAINER_TOP }) as DOMRect;
  const drawn = document.createElement("div");
  drawn.getBoundingClientRect = () =>
    ({ height: 1_000 + grown, top: CONTAINER_TOP - container.scrollTop }) as DOMRect;
  const block = document.createElement("section");
  block.setAttribute("data-block-id", "answer");
  block.getBoundingClientRect = () =>
    ({ top: CONTAINER_TOP + 600 + grown - container.scrollTop }) as DOMRect;
  drawn.append(block);
  container.append(drawn);
  document.body.append(container);
  try {
    expect(scrollBlockToTop("answer", container, drawn)).toBe(true);
    expect(container.scrollTop).toBe(600);

    // What stands above it draws at its full height: 450 px more than it stood at.
    grown = 450;
    sizes.resize(drawn);
    await waitFor(() => expect(container.scrollTop).toBe(1_050));
  } finally {
    cancelBlockScroll();
    container.remove();
    sizes.restore();
  }
});
