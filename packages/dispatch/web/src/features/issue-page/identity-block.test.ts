import { expect, mock, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import {
  COLUMNS_DROP_PROPERTY,
  COLUMNS_ROW_ATTRIBUTE,
  HEADER_SCROLLS_QUERY,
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

test("the columns' drop follows their row before it sticks, skips stuck scrolls and changes only when needed", () => {
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const original = globalThis.ResizeObserver;
  const watched = new Set<Element>();
  let resize = () => {};
  globalThis.ResizeObserver = class {
    constructor(callback: () => void) {
      resize = callback;
    }
    observe(element: Element) {
      watched.add(element);
    }
    unobserve(element: Element) {
      watched.delete(element);
    }
    disconnect() {
      watched.clear();
    }
  } as unknown as typeof ResizeObserver;
  const holder = document.createElement("div");
  const block = { current: document.createElement("header") };
  const columns = document.createElement("div");
  columns.setAttribute(COLUMNS_ROW_ATTRIBUTE, "");
  holder.append(block.current, columns);
  document.body.append(holder);
  let height = 60;
  let rowTop = 152;
  const bandBox = spyOn(block.current, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, 400, height)
  );
  const rowBox = spyOn(columns, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, rowTop - window.scrollY, 400, 900)
  );
  // happy-dom lazily binds methods onto the target behind its style Proxy. Assign the
  // call-through counter through its set trap so calls reach it even if setProperty was
  // bound before this test. Restore the bound original afterwards.
  const style = document.documentElement.style;
  const setProperty = style.setProperty;
  const writes = mock((...write: Parameters<CSSStyleDeclaration["setProperty"]>) =>
    setProperty.apply(style, write)
  );
  style.setProperty = writes;
  const dropWrites = () =>
    writes.mock.calls.filter(([property]) => property === COLUMNS_DROP_PROPERTY).length;
  let unmount: (() => void) | undefined;
  const scrollTo = (y: number) =>
    act(() => {
      scrolledTo(y);
      window.dispatchEvent(new Event("scroll"));
    });
  try {
    scrolledTo(0);
    unmount = renderHook(() => useIdentityBlock(block)).unmount;
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("92px");
    expect(watched.has(block.current)).toBe(true);
    expect(watched.has(holder)).toBe(true);
    expect(dropWrites()).toBe(1);

    act(() => resize());
    expect(dropWrites()).toBe(1);
    scrollTo(20);
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("72px");
    scrollTo(92);
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("0px");
    const readsAtSticking = rowBox.mock.calls.length;
    const writesAtSticking = dropWrites();
    scrollTo(120);
    scrollTo(100);
    expect(rowBox.mock.calls.length).toBe(readsAtSticking);
    expect(dropWrites()).toBe(writesAtSticking);
    scrollTo(10);
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("82px");

    // A resize remeasures both the band and the row, even without another page scroll.
    height = 42;
    rowTop = 134;
    act(() => window.dispatchEvent(new Event("resize")));
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("82px");
    expect(dropWrites()).toBe(writesAtSticking + 1);
    rowTop += 30;
    act(() => resize());
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("112px");
    unmount();
    expect(style.getPropertyValue(COLUMNS_DROP_PROPERTY)).toBe("");
    expect(watched.size).toBe(0);
    const readsAfterUnmount = rowBox.mock.calls.length;
    scrollTo(0);
    act(() => window.dispatchEvent(new Event("resize")));
    expect(rowBox.mock.calls.length).toBe(readsAfterUnmount);
  } finally {
    unmount?.();
    style.setProperty = setProperty;
    bandBox.mockRestore();
    rowBox.mockRestore();
    holder.remove();
    globalThis.ResizeObserver = original;
    if (scrollY === undefined) {
      Reflect.deleteProperty(window, "scrollY");
    } else {
      Object.defineProperty(window, "scrollY", scrollY);
    }
  }
});
