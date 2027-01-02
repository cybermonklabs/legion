import { afterEach, expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { holdsBothPanes, useInboxPhonePage } from "./useInboxLayout";

const originalMatchMedia = window.matchMedia;

afterEach(() => {
  window.matchMedia = originalMatchMedia;
  document.getElementById("main-content")?.remove();
});

function windowIsNarrow(narrow: boolean): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: narrow,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

function pageColumn(width: number): void {
  const column = document.createElement("main");
  column.id = "main-content";
  Object.defineProperty(column, "clientWidth", { configurable: true, value: width });
  document.body.append(column);
}

test("a box holds the list beside the reading pane from 832 px, and a box with no width says nothing", () => {
  expect(holdsBothPanes(undefined)).toBeUndefined();
  expect(holdsBothPanes(0)).toBeUndefined();
  expect(holdsBothPanes(784)).toBe(false);
  expect(holdsBothPanes(831)).toBe(false);
  expect(holdsBothPanes(832)).toBe(true);
  expect(holdsBothPanes(1200)).toBe(true);
});

test("in a wide window the Inbox draws its phone layout when the page's column is narrower than 832 px", () => {
  windowIsNarrow(false);
  pageColumn(784);
  expect(renderHook(() => useInboxPhonePage()).result.current).toBe(true);
});

test("in a wide window the Inbox draws its two columns when the page's column holds them", () => {
  windowIsNarrow(false);
  pageColumn(1200);
  expect(renderHook(() => useInboxPhonePage()).result.current).toBe(false);
});

test("in a narrow window the Inbox draws its phone layout whatever the page's column", () => {
  windowIsNarrow(true);
  pageColumn(1200);
  expect(renderHook(() => useInboxPhonePage()).result.current).toBe(true);
});
