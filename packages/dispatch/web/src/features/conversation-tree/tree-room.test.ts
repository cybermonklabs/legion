import { afterEach, expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { roomToScroll, useRowsBelowStill } from "./tree-room";

const WINDOW = 800;

function pageOf({
  content,
  least,
  scrollTop = 0,
}: Record<"content" | "least", number> & {
  scrollTop?: number;
}) {
  const room = document.createElement("div");
  const box = document.createElement("div");
  const grown = () => Number.parseFloat(room.style.height) || 0;
  const long = () => Math.max(content + grown(), least);
  Object.defineProperty(room, "offsetHeight", { get: grown });
  Object.defineProperty(box, "clientHeight", { value: WINDOW });
  Object.defineProperty(box, "scrollHeight", { get: () => Math.max(long(), WINDOW) });
  box.scrollTop = scrollTop;
  return {
    box,
    grown,
    room,
    scroller: () => (long() > WINDOW ? box : null),
    scrolls: () => box.scrollHeight - WINDOW,
  };
}

const PAGES = [
  ["shorter than the window", { content: 300, least: 0 }],
  ["held longer than the window by its least height", { content: 300, least: 892 }],
  ["longer than the window", { content: 850, least: 0 }],
] as const;

test.each(PAGES)("a page %s gets the room to scroll by what moved, and no more", (_name, page) => {
  const { box, room, scroller, scrolls } = pageOf(page);
  expect(roomToScroll(room, scroller, 120.4)).toBe(box);
  expect(scrolls()).toBeGreaterThanOrEqual(120.4);
  expect(scrolls()).toBeLessThan(122);
});

test.each([
  ["moved up", { content: 300, least: 892 }, -10],
  ["has the room already", { content: 1200, least: 0 }, 120],
] as const)("a page whose row %s gets no room", (_name, page, moved) => {
  const { box, grown, room, scroller } = pageOf(page);
  expect(roomToScroll(room, scroller, moved)).toBe(box);
  expect(grown()).toBe(0);
});

test("a short page with no room to grow stays without a scroller", () => {
  const { scroller } = pageOf({ content: 300, least: 0 });
  expect(roomToScroll(null, scroller, 120)).toBeNull();
});

const originalObserver = globalThis.ResizeObserver;
let watchers: ResizeObserverCallback[] = [];

afterEach(() => {
  globalThis.ResizeObserver = originalObserver;
  watchers = [];
});

const PANE = 600;

function paneOf({
  above,
  below,
  scrollTop = 0,
}: Record<"above" | "below", number> & {
  scrollTop?: number;
}) {
  let high = above;
  let scroll = scrollTop;
  const box = document.createElement("div");
  const part = document.createElement("div");
  const room = document.createElement("div");
  const grown = () => Number.parseFloat(room.style.height) || 0;
  const content = () => high + below + grown();
  const client = () => Math.min(content(), PANE);
  Object.defineProperty(room, "offsetHeight", { get: grown });
  Object.defineProperties(box, {
    clientHeight: { get: client },
    scrollHeight: { get: () => Math.max(content(), client()) },
    scrollTop: {
      get: () => scroll,
      set: (value: number) => {
        scroll = Math.max(0, Math.min(value, Math.max(content(), client()) - client()));
      },
    },
  });
  box.getBoundingClientRect = () => ({ bottom: client(), top: 0 }) as DOMRect;
  part.getBoundingClientRect = () =>
    ({ bottom: high - scroll, height: high, top: -scroll }) as DOMRect;
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      watchers.push(callback);
    }
    observe() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  renderHook(() => useRowsBelowStill(part, { current: box }, { current: room }));
  return {
    box,
    resize: (to: number, { anchored = false } = {}) => {
      const by = to - high;
      high = to;
      if (anchored) box.scrollTop = scroll + by;
      act(() => {
        for (const watch of watchers) watch([], {} as ResizeObserver);
      });
    },
    readerScrolls: (to: number) => {
      box.scrollTop = to;
      box.dispatchEvent(new Event("scroll"));
    },
    rowsAt: () => high - scroll,
  };
}

test("a part above the rows that grows while a row under it is in sight scrolls its box by as much, with the room to do it in a short box", () => {
  const pane = paneOf({ above: 265, below: 200 });
  const before = pane.rowsAt();
  pane.resize(425);
  expect(pane.box.scrollTop).toBe(160);
  expect(pane.rowsAt()).toBe(before);
});

test("a part above the rows that shrinks scrolls its box back by as much", () => {
  const pane = paneOf({ above: 425, below: 900, scrollTop: 200 });
  const before = pane.rowsAt();
  pane.resize(265);
  expect(pane.rowsAt()).toBe(before);
});

test("a box the browser's own scroll anchoring already held is not scrolled again", () => {
  const pane = paneOf({ above: 265, below: 900, scrollTop: 100 });
  const before = pane.rowsAt();
  pane.resize(425, { anchored: true });
  expect(pane.box.scrollTop).toBe(260);
  expect(pane.rowsAt()).toBe(before);
});

test("the reader's own scroll before the part grows stands: the rows stay where the reader put them", () => {
  const pane = paneOf({ above: 265, below: 900 });
  pane.readerScrolls(100);
  const before = pane.rowsAt();
  pane.resize(425);
  expect(pane.rowsAt()).toBe(before);
});

test("a part that fills the box's view when it grows moves nothing: no row under it was in sight", () => {
  const pane = paneOf({ above: 700, below: 200 });
  pane.resize(800);
  expect(pane.box.scrollTop).toBe(0);
});

test("a part drawn where it was not drawn moves nothing", () => {
  const pane = paneOf({ above: 0, below: 200 });
  pane.resize(265);
  expect(pane.box.scrollTop).toBe(0);
});
