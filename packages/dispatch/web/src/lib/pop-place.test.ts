import { afterEach, beforeEach, expect, test } from "bun:test";

import { popPlace } from "./pop-place";

const ownHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");

beforeEach(() => {
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 600, writable: true });
});

afterEach(() => {
  if (ownHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
  else Object.defineProperty(window, "innerHeight", ownHeight);
});

function list(height: number): HTMLElement {
  const box = document.createElement("div");
  Object.defineProperty(box, "offsetHeight", { value: height });
  Object.defineProperty(box, "offsetWidth", { value: 320 });
  return box;
}

const line = new DOMRect(16, 476, 300, 24);

test("with no side kept, a list stands under the line where it fits there, and above it where only that side fits", () => {
  expect(popPlace(line, list(54))).toMatchObject({ side: "below", top: 504 });
  expect(popPlace(line, list(210))).toMatchObject({ side: "above", top: 262 });
});

test("a list kept above the line stays above it, its foot on the line's head, when its rows narrow to fit under it", () => {
  expect(popPlace(line, list(54), "above")).toMatchObject({ side: "above", top: 418 });
});

test("a list kept under the line moves above it once it no longer fits under it and fits above it", () => {
  expect(popPlace(line, list(210), "below")).toMatchObject({ side: "above", top: 262 });
});

test("a list that fits on neither side keeps its side and stays in the window", () => {
  const near = new DOMRect(16, 120, 300, 24);
  expect(popPlace(near, list(500), "above")).toMatchObject({ side: "above", top: 4 });
  expect(popPlace(near, list(500), "below")).toMatchObject({ side: "below", top: 96 });
});
