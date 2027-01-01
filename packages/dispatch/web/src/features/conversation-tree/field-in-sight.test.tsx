import { afterEach, beforeEach, expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { useFieldInSight } from "./field-in-sight";

const LINE = 24;

const lineHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
const scrollBy = window.scrollBy;

beforeEach(() => {
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this instanceof HTMLSpanElement ? LINE : 0;
    },
  });
});

afterEach(() => {
  if (lineHeight !== undefined) {
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", lineHeight);
  }
  window.scrollBy = scrollBy;
  for (const name of ["visualViewport", "innerHeight", "scrollY"]) {
    Reflect.deleteProperty(window, name);
  }
  for (const name of ["scrollHeight", "clientHeight"]) {
    Reflect.deleteProperty(document.documentElement, name);
  }
  document.body.replaceChildren();
});

function phone({
  fieldTop = 488,
  fieldHeight = LINE,
  pageHeight = 5000,
  room = 664,
  inTree = true,
  pane = false,
}: {
  readonly fieldTop?: number;
  readonly fieldHeight?: number;
  readonly pageHeight?: number;
  readonly room?: number;
  readonly inTree?: boolean;
  readonly pane?: boolean;
} = {}) {
  let page = 0;
  let inside = 0;
  const viewport = Object.assign(new EventTarget(), { height: room, offsetTop: 0 });
  Object.defineProperty(window, "visualViewport", { configurable: true, value: viewport });
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 664 });
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => page });
  Object.defineProperty(document.documentElement, "scrollHeight", {
    configurable: true,
    value: pageHeight,
  });
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    value: 664,
  });
  window.scrollBy = ((_across: number, down: number) => {
    page += down;
  }) as typeof window.scrollBy;
  const scroller = document.createElement("div");
  const tab = document.createElement("div");
  const field = document.createElement("textarea");
  if (pane) {
    scroller.style.overflowY = "auto";
    Object.defineProperty(scroller, "scrollHeight", { value: 3000 });
    Object.defineProperty(scroller, "clientHeight", { value: 664 });
    Object.defineProperty(scroller, "scrollTop", {
      get: () => inside,
      set: (value: number) => {
        inside = value;
      },
    });
    scroller.getBoundingClientRect = () => ({ bottom: 664, top: 0 }) as DOMRect;
  }
  scroller.append(tab);
  document.body.append(scroller);
  if (inTree) tab.append(field);
  else document.body.append(field);
  field.getBoundingClientRect = () => {
    const top = fieldTop - page - inside;
    return { bottom: top + fieldHeight, top } as DOMRect;
  };
  const hook = renderHook(() => useFieldInSight(tab));
  field.focus();
  return {
    hook,
    inside: () => inside,
    page: () => page,
    async keyboard(height: number, offsetTop = 0) {
      viewport.height = height;
      viewport.offsetTop = offsetTop;
      viewport.dispatchEvent(new Event("resize"));
      await new Promise((frame) => requestAnimationFrame(frame));
    },
  };
}

test("as on an iPhone, only the visual viewport shrinks under a tree field: the page scrolls just far enough that the caret stands above the keyboard", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("the caret's line comes into sight, not the foot of a taller field", async () => {
  const drawn = phone({ fieldHeight: 4 * LINE, fieldTop: 430 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(430 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("a caret already in sight above the keyboard is not moved", async () => {
  const drawn = phone({ fieldTop: 100 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a caret the browser already brought into a visual viewport it moved down is not moved again", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345, 200);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a room that grows moves nothing, even with the caret below it", async () => {
  const drawn = phone({ fieldTop: 700, room: 345 });
  try {
    await drawn.keyboard(500);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own finger scroll, a keyboard that grows taller moves nothing", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    expect(drawn.page()).toBe(488 + LINE - 500);
    window.dispatchEvent(new Event("touchmove"));
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 500);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own scroll and the keyboard put away, a second tap on the same field brings its caret above the keyboard again", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    window.dispatchEvent(new Event("touchmove"));
    await drawn.keyboard(664);
    document.querySelector("textarea")?.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own scroll and the keyboard put away, the next field opened in the tree comes above the keyboard", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    window.dispatchEvent(new Event("touchmove"));
    await drawn.keyboard(664);
    const next = document.createElement("textarea");
    document.querySelector("textarea")?.parentElement?.append(next);
    next.getBoundingClientRect = () => {
      const top = 600 - drawn.page();
      return { bottom: top + LINE, top } as DOMRect;
    };
    next.focus();
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(600 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("a field outside the tree is left to its own page", async () => {
  const drawn = phone({ inTree: false });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a page that does not scroll is not moved, so a page that holds its header in place keeps it there", async () => {
  const drawn = phone({ pageHeight: 664 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a tree in a box that scrolls on its own moves that box, not the page", async () => {
  const drawn = phone({ pane: true });
  try {
    await drawn.keyboard(345);
    expect(drawn.inside()).toBe(488 + LINE - 345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});
