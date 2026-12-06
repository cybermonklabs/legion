import { expect, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import {
  bringOnScreen,
  HEADER_SCROLLS_QUERY,
  HEADING_LINE_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
  publishHeadingHeads,
  useIdentityBlock,
} from "./identity-block";

/** Leaves the page `y` pixels down, as a scroll leaves `window.scrollY`. */
function scrolledTo(y: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value: y, writable: true });
}

// R11: the identity block draws its shadow once the page has scrolled more than 40 px, as the
// prototype's `#hdr-sticky.stuck` does (`scrollY > 40`), and not at the first pixel; a place
// the page restores past 40 px draws it in the commit that restores it.
test("the header's shadow appears only after 40 px of scroll", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  // happy-dom has no `ResizeObserver`, and the block's height is no part of this case.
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

// At 760 px and below the header scrolls away with the page and the filter row is the band that
// stays, so the header is never stuck there and draws no shadow, however far the page has
// scrolled; once the width passes 760 px, the same place draws it.
test("the header draws no shadow where it scrolls away", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  const originalMatchMedia = window.matchMedia;
  // happy-dom has no `ResizeObserver`, and the block's height is no part of this case.
  globalThis.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  // A width the test moves while the hook is mounted: happy-dom delivers no `change` to a list
  // made before its viewport moves, so each list answers the one width and hears it move.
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

// Design part 3: what stays at the top of the screen holds the view's heading line, which hangs
// under the band. The page's one rule places a row of a group under the line clear of it as well
// - an entry of Decisions a link landed on stood with its first 27 px under it - and leaves a
// group's head at the band's edge, where the line names its group in the head's place. Here the
// band is 100 px and the line 36 px, and each element stands 110 px down, 40 px tall.
test("a row under the heading line is placed clear of it, and a group's head clears the band alone", () => {
  const root = document.documentElement;
  root.style.setProperty(IDENTITY_HEIGHT_PROPERTY, "100px");
  root.style.setProperty(HEADING_LINE_HEIGHT_PROPERTY, "36px");
  const group = document.createElement("div");
  group.innerHTML = '<div data-head=""></div><div data-row=""></div>';
  document.body.append(group);
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 110, 300, 40)
  );
  const moves = spyOn(window, "scrollBy").mockImplementation(() => {});
  const moved = (element: Element | null): number[] => {
    moves.mockClear();
    bringOnScreen(element as HTMLElement);
    return moves.mock.calls.map((call) => (call as unknown as [number, number])[1]);
  };
  try {
    publishHeadingHeads("[data-head]");
    // 110 px less the band, the line and the 8 px a placed row keeps from them.
    expect(moved(group.querySelector("[data-row]")), "the row stayed under the line").toEqual([
      -34,
    ]);
    expect(moved(group.querySelector("[data-head]")), "the head was placed under the line").toEqual(
      []
    );
    expect(moved(group), "what holds a head was placed under the line").toEqual([]);
    // A view that offers the line no groups draws none over its rows.
    publishHeadingHeads(undefined);
    expect(moved(group.querySelector("[data-row]")), "a row with no line over it moved").toEqual(
      []
    );
  } finally {
    publishHeadingHeads(undefined);
    boxes.mockRestore();
    moves.mockRestore();
    group.remove();
    root.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    root.style.removeProperty(HEADING_LINE_HEIGHT_PROPERTY);
  }
});
