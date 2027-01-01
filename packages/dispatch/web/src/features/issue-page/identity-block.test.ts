import { expect, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import {
  bringOnScreen,
  CLEARANCE,
  FOOT_HEIGHT_PROPERTY,
  HEADER_SCROLLS_QUERY,
  IDENTITY_HEIGHT_PROPERTY,
  useIdentityBlock,
} from "./identity-block";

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

test("an item brought on screen from below or from above stands whole between the band and the foot, whatever room it leaves", () => {
  const published = document.documentElement.style;
  const [band, foot] = [50, 60];
  const room = window.innerHeight - band - foot;
  const item = document.createElement("div");
  let top = 0;
  let height = 0;
  const box = spyOn(item, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, top, 300, height)
  );
  const scrolled = spyOn(window, "scrollBy").mockImplementation(((_across: number, by: number) => {
    top -= by;
  }) as typeof window.scrollBy);
  published.setProperty(IDENTITY_HEIGHT_PROPERTY, `${band}px`);
  published.setProperty(FOOT_HEIGHT_PROPERTY, `${foot}px`);
  try {
    for (const [spare, under] of [
      [100, CLEARANCE],
      [2 * CLEARANCE, CLEARANCE],
      [CLEARANCE, CLEARANCE / 2],
      [2, 1],
      [0, 0],
    ] as const) {
      height = room - spare;
      top = window.innerHeight + 400;
      bringOnScreen(item);
      expect(
        [top - band, window.innerHeight - foot - (top + height)],
        `the room over and under an item from below that leaves ${spare} px`
      ).toEqual([spare - under, under]);
      top = -400 - height;
      bringOnScreen(item);
      expect(
        [top - band, window.innerHeight - foot - (top + height)],
        `the room over and under an item from above that leaves ${spare} px`
      ).toEqual([under, spare - under]);
    }
  } finally {
    published.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    published.removeProperty(FOOT_HEIGHT_PROPERTY);
    scrolled.mockRestore();
    box.mockRestore();
  }
});
