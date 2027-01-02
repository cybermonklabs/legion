import { expect, test } from "bun:test";

import { roomToScroll } from "./tree-room";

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
