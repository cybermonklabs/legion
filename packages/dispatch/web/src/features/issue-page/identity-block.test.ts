import { expect, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { bringOnScreen, FOOT_HEIGHT_PROPERTY, HEADER_SCROLLS_QUERY, useIdentityBlock } from "./identity-block";

function scrolledTo(y: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value: y, writable: true });
}

test("the header's shadow appears only after 40 px of scroll", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  const block = { current: document.createElement("header") };
  try {
    scrolledTo(0);
    const scrolled = renderHook(() => useIdentityBlock(block));
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      scrolledTo(40);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      scrolledTo(41);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(true);
    scrolled.unmount();

    scrolledTo(0);
    const restored = renderHook(() => useIdentityBlock(block, 41));
    expect(restored.result.current.condensed).toBe(true);
    restored.unmount();
  } finally {
    globalThis.ResizeObserver = original;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("the header draws no shadow where it scrolls away", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  const originalMatchMedia = window.matchMedia;
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  const changes: ((event: Event) => void)[] = [];
  let narrow = true;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: (type: string, listener: EventListenerOrEventListenerObject | null) => {
        if (type === "change" && typeof listener === "function") changes.push(listener);
      },
      addListener: () => {},
      dispatchEvent: () => true,
      get matches() {
        return query === HEADER_SCROLLS_QUERY && narrow;
      },
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const block = { current: document.createElement("header") };
  try {
    scrolledTo(0);
    const scrolled = renderHook(() => useIdentityBlock(block));
    act(() => {
      scrolledTo(41);
      window.dispatchEvent(new Event("scroll"));
    });
    expect(scrolled.result.current.condensed).toBe(false);
    act(() => {
      narrow = false;
      for (const change of changes) change(new Event("change"));
    });
    expect(scrolled.result.current.condensed).toBe(true);
    scrolled.unmount();
  } finally {
    globalThis.ResizeObserver = original;
    window.matchMedia = originalMatchMedia;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});

test("a row above the composer stays in reach when Review joins it at the foot", () => {
  const row = document.createElement("div");
  row.getBoundingClientRect = () => new DOMRect(0, window.innerHeight - 100, 240, 20);
  const published = document.documentElement.style;
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  const previous = published.getPropertyValue(FOOT_HEIGHT_PROPERTY);
  const review = published.getPropertyValue("--review-panel-inset");
  try {
    published.setProperty(FOOT_HEIGHT_PROPERTY, "44px");
    published.removeProperty("--review-panel-inset");
    bringOnScreen(row);
    expect(scrolled).not.toHaveBeenCalled();
    published.setProperty("--review-panel-inset", "61px");
    bringOnScreen(row);
    expect(scrolled).toHaveBeenCalledWith(0, 33);
    published.removeProperty("--review-panel-inset");
    bringOnScreen(row);
    expect(scrolled).toHaveBeenCalledTimes(1);
  } finally {
    scrolled.mockRestore();
    published.setProperty(FOOT_HEIGHT_PROPERTY, previous);
    published.setProperty("--review-panel-inset", review);
  }
});
