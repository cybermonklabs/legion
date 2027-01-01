import { afterEach, expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { useKeepTreePlace } from "./keep-tree-place";

const original = globalThis.ResizeObserver;

let observers: FakeObserver[] = [];

class FakeObserver {
  readonly targets = new Set<Element>();
  constructor(readonly callback: ResizeObserverCallback) {
    observers.push(this);
  }
  observe(element: Element) {
    this.targets.add(element);
  }
  unobserve(element: Element) {
    this.targets.delete(element);
  }
  disconnect() {
    this.targets.clear();
  }
}

afterEach(() => {
  globalThis.ResizeObserver = original;
  document.body.replaceChildren();
  observers = [];
});

function page() {
  let scroll = 0;
  let grown = 0;
  let hidden = false;
  const scroller = document.createElement("div");
  scroller.style.overflowY = "auto";
  const above = document.createElement("div");
  const tab = document.createElement("div");
  scroller.append(above, tab);
  document.body.append(scroller);
  Object.defineProperty(scroller, "scrollTop", {
    get: () => scroll,
    set: (value: number) => {
      scroll = value;
    },
  });
  tab.getBoundingClientRect = () => ({ top: hidden ? 0 : 300 + grown - scroll }) as DOMRect;
  tab.getClientRects = () =>
    (hidden ? [] : [tab.getBoundingClientRect()]) as unknown as DOMRectList;
  globalThis.ResizeObserver = FakeObserver as unknown as typeof ResizeObserver;
  const hook = renderHook(() => useKeepTreePlace(tab));
  const sizesChanged = () => {
    for (const observer of observers) {
      if (observer.targets.has(above)) observer.callback([], observer as unknown as ResizeObserver);
    }
  };
  return {
    hook,
    scroll: () => scroll,
    grow(by: number) {
      grown += by;
      sizesChanged();
    },
    show(shown: boolean) {
      hidden = !shown;
      sizesChanged();
    },
    scrollBeforeItsEvent(to: number) {
      scroll = to;
    },
    sizesChanged,
  };
}

test("a part above the tab that grows moves the scroll with it, so the tab stays where the reader sees it", () => {
  const drawn = page();
  try {
    drawn.grow(40);
    expect(drawn.scroll()).toBe(40);
  } finally {
    drawn.hook.unmount();
  }
});

test("a scroll whose scroll event has not come before a size change stands: the page's own move to a row is not taken back", () => {
  const drawn = page();
  try {
    drawn.scrollBeforeItsEvent(316);
    drawn.sizesChanged();
    expect(drawn.scroll()).toBe(316);
    drawn.grow(40);
    expect(drawn.scroll()).toBe(356);
  } finally {
    drawn.hook.unmount();
  }
});

test("a tree that was hidden and is shown again leaves the page where it stands", () => {
  const drawn = page();
  try {
    drawn.show(false);
    expect(drawn.scroll()).toBe(0);
    drawn.show(true);
    expect(drawn.scroll()).toBe(0);
    drawn.grow(40);
    expect(drawn.scroll()).toBe(40);
  } finally {
    drawn.hook.unmount();
  }
});
