import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: this file sends the pointer's own clientX/clientY and a pointerout's relatedTarget, neither of which user-event's hover and unhover can set.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  createRef,
  Fragment,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { disarm } from "../../__tests__/armed-press";
import { nextFrame } from "../../__tests__/frames";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { ControlRow } from "../../components/ControlRow";
import { CONTROL } from "../../components/control-names";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { thePageLeftItThere, whatScrolls } from "../doc/readers-place";
import { type AnchorRow, claimBox, ViewportAnchor } from "./ViewportAnchor";

const ROW_HEIGHT = 50;
const LIST_TOP = 100;
const VIEWPORT_HEIGHT = 600;

const anchor = createRef<ViewportAnchor>();
const scrollerRef = createRef<HTMLDivElement>();

function chosen(): AnchorRow | null {
  const current = anchor.current?.current() ?? null;
  return current === null ? null : { id: current.id, via: current.via };
}

const anchoringSeen: string[] = [];

const scrollBox = (): HTMLElement => scrollerRef.current ?? document.documentElement;

function CommitProbe(): null {
  useLayoutEffect(() => {
    anchoringSeen.push(scrollBox().style.getPropertyValue("overflow-anchor"));
  });
  return null;
}

function List({
  arriving,
  banner = false,
  children,
  enabled,
  groups,
  headings,
  leaving,
  ownsScrollAnchoring,
  rows,
  scroller,
  trailing,
}: {
  arriving?: (id: string) => boolean;
  banner?: boolean;
  children?: ReactNode;
  enabled?: () => boolean;
  groups?: Readonly<Record<string, string>>;
  headings?: readonly string[];
  leaving?: (id: string) => boolean;
  ownsScrollAnchoring?: boolean | "document";
  rows: string[];
  scroller?: RefObject<HTMLDivElement | null>;
  trailing?: readonly string[];
}): ReactNode {
  const list = (
    <ViewportAnchor
      arriving={arriving}
      enabled={enabled}
      group="data-group"
      item="data-row"
      leaving={leaving}
      ownsScrollAnchoring={ownsScrollAnchoring}
      ref={anchor}
      scroller={scroller}
    >
      {rows.map((id) => (
        <Fragment key={id}>
          {headings?.includes(id) === true ? <div data-heading={id} /> : null}
          <div data-group={groups?.[id] ?? "one"} data-row={id} tabIndex={-1}>
            <button type="button">{id}</button>
          </div>
          {trailing?.includes(id) === true ? <div data-heading={`more-${id}`} /> : null}
        </Fragment>
      ))}
      <CommitProbe />
      {children}
    </ViewportAnchor>
  );
  const page = (
    <>
      {banner ? <div data-banner="" /> : null}
      {list}
    </>
  );
  return scroller === undefined ? (
    page
  ) : (
    <div data-scroller="" ref={scroller}>
      {page}
    </div>
  );
}

const CONTROL_HEIGHT = 20;
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-row]")];
const laidOut = () => [...document.querySelectorAll<HTMLElement>("[data-row], [data-heading]")];
const viewportTop = (id: string) =>
  document.querySelector(`[data-row="${id}"]`)?.getBoundingClientRect().top;
const controlTop = (id: string) =>
  document.querySelector(`[data-row="${id}"] button`)?.getBoundingClientRect().top;
const headingTop = (id: string) =>
  document.querySelector(`[data-heading="${id}"]`)?.getBoundingClientRect().top;
const BANNER_HEIGHT = 52;
const listStart = () =>
  listTop + (document.querySelector("[data-banner]") === null ? 0 : BANNER_HEIGHT);

let listTop = LIST_TOP;
let contentLeft = 0;
let contentWidth = 100;
let heights: Record<string, number> = {};
let scrollYDescriptor: PropertyDescriptor | undefined;
let innerHeightDescriptor: PropertyDescriptor | undefined;
let originalScrollBy: typeof window.scrollBy;
let restoreSpies: (() => void)[] = [];

const heightOf = (row: Element) => heights[row.getAttribute("data-row") ?? ""] ?? ROW_HEIGHT;
const listHeight = () => rows().reduce((sum, row) => sum + heightOf(row), 0);
function rowOffset(row: Element): number {
  let offset = 0;
  for (const one of rows()) {
    if (one === row) break;
    offset += heightOf(one);
  }
  return offset;
}

function rowAtDepth(depth: number): HTMLElement | null {
  let top = 0;
  for (const row of rows()) {
    if (depth >= top && depth < top + heightOf(row)) return row;
    top += heightOf(row);
  }
  return null;
}

function drawnApart(element: Element): DOMRect | null {
  if (element.hasAttribute("data-scroller")) return null;
  const row = element.closest("[data-row]");
  const control = row !== null && row !== element;
  if (!control && Object.keys(heights).length === 0) return null;
  let top = listTop - (scrollerRef.current?.scrollTop ?? window.scrollY);
  let height = listHeight();
  if (row !== null) {
    top += rowOffset(row);
    height = heightOf(row);
  }
  if (control) {
    top += height - CONTROL_HEIGHT;
    height = CONTROL_HEIGHT;
  }
  return {
    bottom: top + height,
    height,
    left: contentLeft,
    right: contentLeft + contentWidth,
    toJSON: () => ({}),
    top,
    width: contentWidth,
    x: contentLeft,
    y: top,
  };
}

function setScrollY(value: number): void {
  Object.defineProperty(window, "scrollY", { configurable: true, value, writable: true });
}

function putBack(key: "innerHeight" | "scrollY", descriptor: PropertyDescriptor | undefined): void {
  if (descriptor === undefined) Reflect.deleteProperty(window, key);
  else Object.defineProperty(window, key, descriptor);
}

beforeEach(() => {
  scrollYDescriptor = Object.getOwnPropertyDescriptor(window, "scrollY");
  innerHeightDescriptor = Object.getOwnPropertyDescriptor(window, "innerHeight");
  originalScrollBy = window.scrollBy;
  listTop = LIST_TOP;
  contentLeft = 0;
  contentWidth = 100;
  heights = {};
  anchoringSeen.length = 0;
  setScrollY(0);
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    const top = typeof x === "number" ? y : x.top;
    if (top !== undefined) setScrollY(window.scrollY + top);
  }) as typeof window.scrollBy;
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: VIEWPORT_HEIGHT,
    writable: true,
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const apart = drawnApart(this);
    if (apart !== null) return apart;
    const all = laidOut();
    const offset = scrollerRef.current?.scrollTop ?? window.scrollY;
    const isScroller = this.hasAttribute("data-scroller");
    const item = this.closest("[data-row], [data-heading]");
    const top = isScroller
      ? 0
      : item !== null
        ? listStart() + all.indexOf(item as HTMLElement) * ROW_HEIGHT - offset
        : listStart() - offset;
    const height = isScroller
      ? VIEWPORT_HEIGHT
      : item !== null
        ? ROW_HEIGHT
        : all.length * ROW_HEIGHT;
    return {
      bottom: top + height,
      height,
      left: isScroller ? 0 : contentLeft,
      right: isScroller ? 100 : contentLeft + contentWidth,
      toJSON: () => ({}),
      top,
      width: isScroller ? 100 : contentWidth,
      x: isScroller ? 0 : contentLeft,
      y: top,
    };
  });
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) => {
    if (_x < 0 || _x > 100) return null;
    const offset = scrollerRef.current?.scrollTop ?? window.scrollY;
    if (Object.keys(heights).length > 0) return rowAtDepth(offset + y - listTop);
    const index = Math.floor((offset + y - listStart()) / ROW_HEIGHT);
    return laidOut()[index] ?? null;
  });
  restoreSpies = [() => rect.mockRestore(), () => point.mockRestore()];
});

afterEach(() => {
  for (const restore of restoreSpies) restore();
  window.scrollBy = originalScrollBy;
  putBack("scrollY", scrollYDescriptor);
  putBack("innerHeight", innerHeightDescriptor);
});

const ids = (count: number, from = 1) => Array.from({ length: count }, (_, i) => `r${from + i}`);

test("a scrolled reader keeps the row at the viewport centre in place when rows are inserted above", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    const before = viewportTop("r7");
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    view.rerender(<List rows={["new-a", "new-b", ...ids(12)]} />);
    expect(viewportTop("r7")).toBe(before);
    expect(window.scrollY).toBe(200);
  } finally {
    view.unmount();
  }
});

test("a reader at the top sees new rows arrive without the view following the centre row", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    expect(chosen()).toBeNull();
    view.rerender(<List rows={["new-a", ...ids(12)]} />);
    expect(window.scrollY).toBe(0);
    expect(viewportTop("new-a")).toBe(LIST_TOP);
  } finally {
    view.unmount();
  }
});

test("the row with focus within is the current node even at the top, ahead of the pointer and the centre", async () => {
  const user = userEvent.setup();
  const view = render(<List rows={ids(12)} />);
  try {
    const focused = document.querySelector<HTMLElement>('[data-row="r3"] button');
    if (focused === null) throw new Error("r3 button missing");
    focused.focus();
    const hovered = document.querySelector<HTMLElement>('[data-row="r5"]');
    if (hovered === null) throw new Error("r5 missing");
    await user.hover(hovered);
    const focusedTop = viewportTop("r3");
    const hoveredTop = viewportTop("r5");

    expect(chosen()).toEqual({ id: "r3", via: "focus" });
    view.rerender(<List rows={["a", "b", "r1", "r2", "r3", "r4", "between", ...ids(8, 5)]} />);

    expect(viewportTop("r3")).toBe(focusedTop);
    expect(viewportTop("r5")).toBe((hoveredTop ?? 0) + ROW_HEIGHT);
    expect(focused).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the row under the pointer is the current node ahead of the centre, and is released when the pointer leaves it", async () => {
  const user = userEvent.setup();
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    const hovered = document.querySelector<HTMLElement>('[data-row="r2"]');
    if (hovered === null) throw new Error("r2 missing");
    await user.hover(hovered);
    const hoveredTop = viewportTop("r2");
    const centreTop = viewportTop("r7");

    expect(chosen()).toEqual({ id: "r2", via: "pointer" });
    view.rerender(<List rows={["a", "r1", "r2", "r3", "between", ...ids(9, 4)]} />);
    expect(viewportTop("r2")).toBe(hoveredTop);
    expect(viewportTop("r7")).toBe((centreTop ?? 0) + ROW_HEIGHT);

    await user.unhover(hovered);
    expect(chosen()?.via).toBe("center");
  } finally {
    view.unmount();
  }
});

test("the pointer moving onto the card a row opened keeps that row the current one, until the card closes", async () => {
  const user = userEvent.setup();
  const view = render(<List rows={ids(12)} />);
  const card = document.createElement("div");
  card.id = "ref-preview";
  document.body.append(card);
  try {
    setScrollY(100);
    const hovered = document.querySelector<HTMLElement>('[data-row="r2"]');
    const reference = hovered?.querySelector("button") ?? null;
    if (hovered === null || reference === null) throw new Error("r2 missing");
    await user.hover(reference);
    expect(chosen()).toEqual({ id: "r2", via: "pointer" });

    reference.setAttribute("aria-describedby", "ref-preview");
    const hoveredTop = viewportTop("r2");
    // user-event's unhover can set no relatedTarget, which is what names the card the pointer went to.
    fireEvent.pointerOut(reference, { relatedTarget: card });

    expect(chosen()).toEqual({ id: "r2", via: "pointer" });
    view.rerender(<List rows={["a", ...ids(12)]} />);
    expect(viewportTop("r2")).toBe(hoveredTop);

    reference.removeAttribute("aria-describedby");
    card.remove();
    expect(chosen()?.via).toBe("center");
  } finally {
    view.unmount();
    card.remove();
  }
});

test("a disabled anchor measures nothing and leaves the scroll alone", () => {
  const view = render(<List enabled={() => false} rows={ids(12)} />);
  try {
    setScrollY(100);
    const rect = spyOn(Element.prototype, "getBoundingClientRect");
    view.rerender(<List enabled={() => false} rows={["new-a", ...ids(12)]} />);
    expect(rect.mock.calls.length).toBe(0);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("a current node that left the list scrolls nothing", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    view.rerender(<List rows={ids(12).filter((id) => id !== "r7")} />);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("a current node that changed group was relocated, not shifted: it is not followed and the view stays", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    view.rerender(
      <List groups={{ r7: "other" }} rows={[...ids(12).filter((id) => id !== "r7"), "r7"]} />
    );
    expect(window.scrollY).toBe(100);
    expect(viewportTop("r8")).toBe(LIST_TOP + 6 * ROW_HEIGHT - 100);
  } finally {
    view.unmount();
  }
});

test("a current node reordered within its group is still followed", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    const before = viewportTop("r7");
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    view.rerender(<List rows={[...ids(4), "r7", "r5", "r6", ...ids(5, 8)]} />);
    expect(viewportTop("r7")).toBe(before);
    expect(window.scrollY).toBe(0);
  } finally {
    view.unmount();
  }
});

test("rows scrolling in an element are pinned by that element's scrollTop, and the window stays", () => {
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    const before = viewportTop("r7");
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    view.rerender(<List rows={["new-a", "new-b", ...ids(12)]} scroller={scrollerRef} />);
    expect(viewportTop("r7")).toBe(before);
    expect(scroller.scrollTop).toBe(200);
    expect(window.scrollY).toBe(0);
  } finally {
    view.unmount();
  }
});

test("the compensation in a scroller is the page's own move, and the reader's scroll is not", () => {
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    expect(thePageLeftItThere(scroller)).toBe(false);

    view.rerender(<List rows={["new-a", "new-b", ...ids(12)]} scroller={scrollerRef} />);

    expect(scroller.scrollTop).toBe(200);
    expect(thePageLeftItThere(scroller)).toBe(true);

    scroller.scrollTop = 420;
    expect(thePageLeftItThere(scroller)).toBe(false);
  } finally {
    view.unmount();
  }
});

test("the compensation in the page itself is the page's own move", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(thePageLeftItThere(null)).toBe(false);

    view.rerender(<List rows={["new-a", "new-b", ...ids(12)]} />);

    expect(window.scrollY).toBe(200);
    expect(thePageLeftItThere(null)).toBe(true);

    setScrollY(640);
    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a row moving under a pointer that has not moved does not become the place it is kept at", () => {
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    const hovered = document.querySelector<HTMLElement>('[data-row="r4"]');
    if (hovered === null) throw new Error("r4 missing");
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 250 });
    const held = viewportTop("r4");

    listTop -= ROW_HEIGHT;
    expect(viewportTop("r4")).toBe((held ?? 0) - ROW_HEIGHT);
    // The browser's own re-dispatch at the unchanged position, which user-event has no form for.
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 250 });

    view.rerender(<List rows={["a", ...ids(12)]} scroller={scrollerRef} />);
    expect(viewportTop("r4")).toBe(held);
  } finally {
    view.unmount();
  }
});

test("a window scroll whose event has not arrived yet is not undone by the next commit", () => {
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    const hovered = document.querySelector<HTMLElement>('[data-row="r4"]');
    if (hovered === null) throw new Error("r4 missing");
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 250 });

    setScrollY(250);
    const at = viewportTop("r4");

    view.rerender(<List rows={[...ids(4), "new", ...ids(8, 5)]} />);
    expect(window.scrollY).toBe(250);
    expect(viewportTop("r4")).toBe(at);
  } finally {
    view.unmount();
  }
});

test("a held row that changed group is not followed to the section it moved to", () => {
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    const hovered = document.querySelector<HTMLElement>('[data-row="r4"]');
    if (hovered === null) throw new Error("r4 missing");
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 250 });

    const moved = [...ids(12).filter((id) => id !== "r4"), "r4"];
    view.rerender(<List groups={{ r4: "other" }} rows={moved} scroller={scrollerRef} />);
    expect(scroller.scrollTop).toBe(100);

    view.rerender(
      <List groups={{ r4: "other" }} rows={[...moved, "r13"]} scroller={scrollerRef} />
    );
    expect(scroller.scrollTop).toBe(100);
    expect(viewportTop("r4")).toBe(LIST_TOP + 11 * ROW_HEIGHT - 100);
  } finally {
    view.unmount();
  }
});

test("a box the browser pulls back to its end after its content shrank keeps the held row in place", () => {
  const RealResizeObserver = globalThis.ResizeObserver;
  const observers: ResizeObserverCallback[] = [];
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      observers.push(callback);
    }
    disconnect() {}
    observe() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
  const resized = () => {
    for (const callback of observers) callback([], undefined as unknown as ResizeObserver);
  };
  listTop = 400;
  const view = render(<List rows={ids(40)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    Object.defineProperty(scroller, "clientHeight", {
      configurable: true,
      value: VIEWPORT_HEIGHT,
    });
    Object.defineProperty(scroller, "scrollHeight", {
      configurable: true,
      get: () => listTop + rows().length * ROW_HEIGHT,
    });
    const focused = controlOf("r34");
    focused.focus();
    // The reader scrolls to 50 px short of the box's end (2,400 - 600 = 1,800).
    scroller.scrollTop = 1750;
    fireEvent.scroll(scroller);
    const held = viewportTop("r34");
    expect(held).toBe(300);

    // box back to its new end. That frame's scroll event runs before its resize observations.
    listTop -= 300;
    scroller.scrollTop = scroller.scrollHeight - scroller.clientHeight;
    expect(scroller.scrollTop).toBe(1500);
    fireEvent.scroll(scroller);
    resized();
    expect(viewportTop("r34")).toBe(held);
    // The scroll event of the anchor's own put-back.
    fireEvent.scroll(scroller);

    listTop -= ROW_HEIGHT;
    resized();
    expect(viewportTop("r34")).toBe(held);
  } finally {
    view.unmount();
    globalThis.ResizeObserver = RealResizeObserver;
  }
});

function drawInBox(drawn: string[], { ownsScrollAnchoring = false } = {}) {
  const RealResizeObserver = globalThis.ResizeObserver;
  const observers: ResizeObserverCallback[] = [];
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      observers.push(callback);
    }
    disconnect() {}
    observe() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
  const view = render(
    <List ownsScrollAnchoring={ownsScrollAnchoring} rows={drawn} scroller={scrollerRef} />
  );
  const scroller = scrollerRef.current;
  if (scroller === null) throw new Error("scroller missing");
  const end = () => Math.max(0, listTop + listHeight() - VIEWPORT_HEIGHT);
  let offset = 0;
  let moved = false;
  let observed = listHeight();
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: VIEWPORT_HEIGHT });
  Object.defineProperty(scroller, "scrollHeight", {
    configurable: true,
    get: () => listTop + listHeight(),
  });
  Object.defineProperty(scroller, "scrollTop", {
    configurable: true,
    get: () => offset,
    set: (value: number) => {
      const next = Math.max(0, Math.min(value, end()));
      if (next !== offset) moved = true;
      offset = next;
    },
  });
  const frame = () => {
    // The pull-back: the setter keeps the offset within the content as it is now.
    scroller.scrollTop = offset;
    if (moved) {
      moved = false;
      fireEvent.scroll(scroller);
    }
    if (listHeight() !== observed) {
      observed = listHeight();
      for (const callback of observers) callback([], undefined as unknown as ResizeObserver);
    }
  };
  return {
    rerender: (next: string[]) =>
      view.rerender(
        <List ownsScrollAnchoring={ownsScrollAnchoring} rows={next} scroller={scrollerRef} />
      ),
    scroller,
    settle: () => {
      frame();
      if (moved) frame();
    },
    unmount: () => {
      view.unmount();
      globalThis.ResizeObserver = RealResizeObserver;
    },
  };
}

test("a focused control at the foot of a long row keeps its place when the row's own content above it shrinks", () => {
  heights = { r3: 1000 };
  const box = drawInBox(ids(40));
  try {
    const focused = controlOf("r3");
    focused.focus();
    box.scroller.scrollTop = 1000;
    box.settle();
    expect(viewportTop("r3")).toBe(-800);
    const held = controlTop("r3");
    expect(held).toBe(180);

    heights = { r3: 200 };
    box.settle();
    expect(controlTop("r3")).toBe(held);
    expect(box.scroller.scrollTop).toBe(200);

    box.rerender(["new", ...ids(40)]);
    expect(controlTop("r3")).toBe(held);
    box.settle();
    expect(controlTop("r3")).toBe(held);
  } finally {
    box.unmount();
  }
});

test("a box pulled back to its end by the whole shrink above the row keeps the row's place for the next change", () => {
  heights = { r2: 150 };
  const box = drawInBox(ids(40));
  try {
    box.scroller.scrollTop = 1600;
    box.settle();
    const hovered = document.querySelector<HTMLElement>('[data-row="r34"]');
    if (hovered === null) throw new Error("r34 missing");
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 270 });
    expect(viewportTop("r34")).toBe(250);

    heights = {};
    box.settle();
    expect(box.scroller.scrollTop).toBe(1500);
    expect(viewportTop("r34")).toBe(250);

    heights = { r2: 150 };
    box.settle();
    expect(viewportTop("r34")).toBe(250);
  } finally {
    box.unmount();
  }
});

test("a box pulled back past the room below the row keeps the row where the pull-back left it, and the focused control's own place from there", () => {
  heights = { r18: 200, r20: 350 };
  const box = drawInBox(ids(20));
  try {
    const focused = controlOf("r18");
    focused.focus();
    box.scroller.scrollTop = 850;
    box.settle();
    expect(viewportTop("r18")).toBe(100);
    expect(controlTop("r18")).toBe(280);

    heights = { r18: 200 };
    box.settle();
    expect(box.scroller.scrollTop).toBe(650);
    expect(viewportTop("r18")).toBe(300);
    expect(controlTop("r18")).toBe(480);

    heights = { r18: 200, r20: 350 };
    box.settle();
    expect(viewportTop("r18")).toBe(300);
    expect(controlTop("r18")).toBe(480);

    heights = { r18: 100, r20: 350 };
    box.settle();
    expect(controlTop("r18")).toBe(480);
  } finally {
    box.unmount();
  }
});

test("a control the focus is moved to by code inside a row keeps its place when that row is cut", () => {
  const RealResizeObserver = globalThis.ResizeObserver;
  const observers: ResizeObserverCallback[] = [];
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      observers.push(callback);
    }
    disconnect() {}
    observe() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
  const resized = () => {
    for (const callback of observers) callback([], undefined as unknown as ResizeObserver);
  };
  heights = { r20: 1000 };
  const view = render(<List rows={ids(30)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: VIEWPORT_HEIGHT });
    Object.defineProperty(scroller, "scrollHeight", {
      configurable: true,
      get: () => listTop + listHeight(),
    });
    // The reader's view: r20's head above it, its control at 400 px.
    scroller.scrollTop = 1630;
    fireEvent.scroll(scroller);
    const control = controlOf("r20");
    control.focus({ preventScroll: true });
    expect(document.activeElement).toBe(control);
    const held = controlTop("r20");
    expect(held).toBe(400);

    heights = { r20: 190 };
    resized();
    expect(controlTop("r20")).toBe(held);
  } finally {
    view.unmount();
    globalThis.ResizeObserver = RealResizeObserver;
  }
});

test("a key pressed on a focused control in a long row lets the row open below its head", async () => {
  const user = userEvent.setup();
  heights = { r3: 400 };
  const box = drawInBox(ids(40));
  try {
    const focused = controlOf("r3");
    focused.focus();
    box.scroller.scrollTop = 100;
    box.settle();
    expect(viewportTop("r3")).toBe(100);
    expect(controlTop("r3")).toBe(480);

    await user.keyboard("{Enter}");
    heights = { r3: 1200 };
    box.settle();
    expect(viewportTop("r3")).toBe(100);
    expect(controlTop("r3")).toBe(1280);
  } finally {
    box.unmount();
  }
});

test("a pointer pressed on a control in a long row lets the row open below its head, the focus it gives included", async () => {
  const user = userEvent.setup();
  heights = { r3: 400 };
  const box = drawInBox(ids(40));
  try {
    const control = controlOf("r3");
    control.focus();
    box.scroller.scrollTop = 100;
    box.settle();
    expect(viewportTop("r3")).toBe(100);
    expect(controlTop("r3")).toBe(480);

    await user.click(control);
    heights = { r3: 1200 };
    box.settle();
    expect(viewportTop("r3")).toBe(100);
    expect(controlTop("r3")).toBe(1280);

    heights = { r3: 400 };
    box.settle();
    control.blur();
    await user.click(control);
    expect(document.activeElement).toBe(control);
    heights = { r3: 1200 };
    box.settle();
    expect(viewportTop("r3")).toBe(100);
    expect(controlTop("r3")).toBe(1280);
  } finally {
    box.unmount();
  }
});

test("a control focused after a press that gave it no focus keeps its place when its row's own content above it shrinks", async () => {
  heights = { r3: 1000 };
  const box = drawInBox(ids(40));
  try {
    const control = controlOf("r3");
    box.scroller.scrollTop = 1000;
    box.settle();
    expect(viewportTop("r3")).toBe(-800);
    expect(controlTop("r3")).toBe(180);

    // A press on the control that gives it no focus, and the task queued as the press ended.
    fireEvent.pointerDown(control);
    fireEvent.pointerUp(control);
    expect(document.activeElement).not.toBe(control);
    const taskRan = Promise.withResolvers<void>();
    window.setTimeout(taskRan.resolve, 0);
    await taskRan.promise;

    control.focus();
    expect(document.activeElement).toBe(control);
    const held = controlTop("r3");
    expect(held).toBe(180);

    heights = { r3: 200 };
    box.settle();
    expect(controlTop("r3")).toBe(held);
  } finally {
    box.unmount();
  }
});

test("the centre anchor stays inside a horizontally scrolled table's visible box", () => {
  contentLeft = -800;
  contentWidth = 2000;
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (!scroller) throw new Error("No scroller");
    scroller.scrollTop = 100;
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    const before = viewportTop("r7");
    view.rerender(<List rows={["new", ...ids(12)]} scroller={scrollerRef} />);
    expect(viewportTop("r7")).toBe(before);
  } finally {
    view.unmount();
  }
});

function drawFrameByFrame(
  drawn: string[],
  {
    enabled,
    ownsScrollAnchoring = false,
  }: { enabled?: () => boolean; ownsScrollAnchoring?: boolean } = {}
) {
  const RealResizeObserver = globalThis.ResizeObserver;
  const observers: ResizeObserverCallback[] = [];
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      observers.push(callback);
    }
    disconnect() {}
    observe() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver;
  const asked = new Map<number, FrameRequestCallback>();
  let last = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    last += 1;
    asked.set(last, callback);
    return last;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((frame) => {
    asked.delete(frame);
  });
  restoreSpies.push(
    () => request.mockRestore(),
    () => cancel.mockRestore()
  );
  const draw = (rows: string[]) => (
    <List
      enabled={enabled}
      ownsScrollAnchoring={ownsScrollAnchoring}
      rows={rows}
      scroller={scrollerRef}
    />
  );
  const view = render(draw(drawn));
  const scroller = scrollerRef.current;
  if (scroller === null) throw new Error("scroller missing");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: VIEWPORT_HEIGHT });
  Object.defineProperty(scroller, "scrollHeight", {
    configurable: true,
    get: () => listTop + listHeight(),
  });
  return {
    frameEnds: () => {
      const due = [...asked.values()];
      asked.clear();
      for (const callback of due) callback(performance.now());
    },
    rerender: (next: string[]) => view.rerender(draw(next)),
    resized: () => {
      for (const callback of observers) callback([], undefined as unknown as ResizeObserver);
    },
    scroller,
    unmount: () => {
      view.unmount();
      globalThis.ResizeObserver = RealResizeObserver;
    },
  };
}

/** The reader's view in the cases below: the box scrolled to 300 px by the reader, and the focus
 *  on r10's control, r10 standing 250 px down the view and its control 280 px down. */
function readerOnR10(scroller: HTMLElement): void {
  scroller.scrollTop = 300;
  fireEvent.scroll(scroller);
  const control = controlOf("r10");
  control.focus();
  expect(viewportTop("r10")).toBe(250);
  expect(controlTop("r10")).toBe(280);
}

function pointerRestsOnR10(scroller: HTMLElement): HTMLElement {
  scroller.scrollTop = 300;
  const row = rowOf("r10");
  // it: user-event's hover sets no point, and sends no move inside the row it is on.
  fireEvent.pointerOver(row, { clientX: 20, clientY: 262 });
  fireEvent.pointerMove(row, { clientX: 20, clientY: 262 });
  fireEvent.pointerMove(row, { clientX: 23, clientY: 263 });
  expect(chosen()).toEqual({ id: "r10", via: "pointer" });
  expect(viewportTop("r10")).toBe(250);
  return row;
}

test("the anchor's own scroll put back in its frame leaves the reader's next scroll the reader's", () => {
  const box = drawFrameByFrame(ids(30));
  try {
    readerOnR10(box.scroller);
    box.rerender(["new", ...ids(30)]);
    expect(box.scroller.scrollTop).toBe(350);
    expect(viewportTop("r10")).toBe(250);
    box.scroller.scrollTop = 300;
    box.frameEnds();

    // The reader scrolls down, and the browser says so.
    box.scroller.scrollTop = 500;
    fireEvent.scroll(box.scroller);
    const seen = controlTop("r10");
    expect(seen).toBe(130);

    listTop -= ROW_HEIGHT;
    box.resized();
    expect(controlTop("r10")).toBe(seen);
  } finally {
    box.unmount();
  }
});

test("two scrolls of the anchor's own in one frame raise one event at the last offset, which records nothing", async () => {
  const user = userEvent.setup();
  const box = drawFrameByFrame(ids(30));
  try {
    readerOnR10(box.scroller);
    await user.keyboard("{Enter}");

    listTop += 30;
    box.resized();
    expect(box.scroller.scrollTop).toBe(330);
    box.rerender(["new", ...ids(30)]);
    expect(box.scroller.scrollTop).toBe(380);
    // The next frame raises one scroll event for both, at the offset the second left, and ends.
    fireEvent.scroll(box.scroller);
    box.frameEnds();
    expect(viewportTop("r10")).toBe(250);

    heights = { r10: 450 };
    box.resized();
    expect(viewportTop("r10")).toBe(250);
    expect(controlTop("r10")).toBe(680);
  } finally {
    box.unmount();
  }
});

test("the reader scrolling after the anchor's own scroll and before its event makes that event the reader's", () => {
  const box = drawFrameByFrame(ids(30));
  try {
    readerOnR10(box.scroller);
    box.rerender(["new", ...ids(30)]);
    expect(box.scroller.scrollTop).toBe(350);
    // The reader scrolls down before the frame's scroll event, which comes at their offset.
    box.scroller.scrollTop = 500;
    fireEvent.scroll(box.scroller);
    box.frameEnds();
    const seen = controlTop("r10");
    expect(seen).toBe(130);

    listTop -= ROW_HEIGHT;
    box.resized();
    expect(controlTop("r10")).toBe(seen);
  } finally {
    box.unmount();
  }
});

test("once the frame of the anchor's own scroll has ended, the reader scrolling to the offset it left is the reader's", () => {
  const box = drawFrameByFrame(ids(30));
  try {
    readerOnR10(box.scroller);
    box.rerender(["new", ...ids(30)]);
    expect(box.scroller.scrollTop).toBe(350);
    box.scroller.scrollTop = 300;
    box.frameEnds();

    listTop -= ROW_HEIGHT;
    box.resized();
    expect(controlTop("r10")).toBe(280);

    // The reader scrolls to the offset the anchor's own scroll left, and the browser says so.
    box.scroller.scrollTop = 350;
    fireEvent.scroll(box.scroller);
    const seen = controlTop("r10");
    expect(seen).toBe(230);

    listTop -= ROW_HEIGHT;
    box.resized();
    expect(controlTop("r10")).toBe(seen);
  } finally {
    box.unmount();
  }
});

test("a place kept in a named box turns the box's own scroll anchoring off until no place is kept", () => {
  const view = render(<List ownsScrollAnchoring rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    const row = document.querySelector<HTMLElement>('[data-row="r3"]');
    if (row === null) throw new Error("r3 missing");
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(row, { clientX: 20, clientY: 220 });
    // which is what records the place where the host takes its box over; user-event sets no point.
    fireEvent.pointerMove(row, { clientX: 20, clientY: 220 });
    expect(chosen()).toEqual({ id: "r3", via: "pointer" });
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("none");

    // The pointer leaves the rows, and with it the place.
    fireEvent.pointerOut(row, { clientX: 20, clientY: 900, relatedTarget: document.body });
    expect(chosen()).toBeNull();
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
  } finally {
    view.unmount();
  }
});

test("while a place is kept in a named box, the anchor watches the box's other children change height", () => {
  const RealResizeObserver = globalThis.ResizeObserver;
  const watched = new Set<Element>();
  globalThis.ResizeObserver = class {
    disconnect() {
      watched.clear();
    }
    observe(target: Element) {
      watched.add(target);
    }
    unobserve(target: Element) {
      watched.delete(target);
    }
  } as unknown as typeof ResizeObserver;
  const view = render(
    <div data-scroller="" ref={scrollerRef}>
      <section data-above="">Above the rows</section>
      <ViewportAnchor item="data-row" ownsScrollAnchoring ref={anchor} scroller={scrollerRef}>
        {ids(12).map((id) => (
          <div data-row={id} key={id}>
            {id}
          </div>
        ))}
      </ViewportAnchor>
    </div>
  );
  try {
    const above = document.querySelector("[data-above]");
    const root = scrollerRef.current?.lastElementChild ?? null;
    const row = document.querySelector<HTMLElement>('[data-row="r3"]');
    if (above === null || root === null || row === null) throw new Error("box missing");
    expect(watched.has(root)).toBe(true);
    expect(watched.has(above)).toBe(false);

    // user-event's hover sends no clientX/clientY of its own, and the pointer's place is what this row measures.
    fireEvent.pointerOver(row, { clientX: 20, clientY: 220 });
    // which is what records the place where the host takes its box over; user-event sets no point.
    fireEvent.pointerMove(row, { clientX: 20, clientY: 220 });
    expect(watched.has(above)).toBe(true);

    // A pointerout to a relatedTarget outside the rows, at a place of the pointer's own, neither of which user-event's unhover can set.
    fireEvent.pointerOut(row, { clientX: 20, clientY: 900, relatedTarget: document.body });
    expect(watched.has(above)).toBe(false);
    expect(watched.has(root)).toBe(true);
  } finally {
    view.unmount();
    globalThis.ResizeObserver = RealResizeObserver;
  }
});

test("a host that does not take its box over keeps the box's own scroll anchoring while a focused row is kept, and watches no other child of the box", () => {
  const RealResizeObserver = globalThis.ResizeObserver;
  const watched = new Set<Element>();
  const observers: ResizeObserverCallback[] = [];
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      observers.push(callback);
    }
    disconnect() {
      watched.clear();
    }
    observe(target: Element) {
      watched.add(target);
    }
    unobserve(target: Element) {
      watched.delete(target);
    }
  } as unknown as typeof ResizeObserver;
  const view = render(
    <div data-scroller="" ref={scrollerRef}>
      <section data-above="">Above the rows</section>
      <ViewportAnchor item="data-row" ref={anchor} scroller={scrollerRef}>
        {ids(40).map((id) => (
          <div data-row={id} key={id} tabIndex={-1}>
            {id}
          </div>
        ))}
      </ViewportAnchor>
    </div>
  );
  try {
    const scroller = scrollerRef.current;
    const above = document.querySelector("[data-above]");
    const root = scroller?.lastElementChild ?? null;
    if (scroller === null || above === null || root === null) throw new Error("box missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    // has no form for; then they focus a row in the view.
    scroller.scrollTop = 1000;
    fireEvent.scroll(scroller);
    rowOf("r23").focus();
    expect(chosen()).toEqual({ id: "r23", via: "focus" });
    const kept = viewportTop("r23");
    expect(kept).toBe(200);
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(watched.has(above)).toBe(false);
    expect(watched.has(root)).toBe(true);

    heights = { r2: 2 * ROW_HEIGHT };
    for (const callback of observers) callback([], undefined as unknown as ResizeObserver);
    expect(viewportTop("r23")).toBe(kept);
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
  } finally {
    view.unmount();
    globalThis.ResizeObserver = RealResizeObserver;
  }
});

test("a scroll event raised before the frame observes a change of height makes the change good at that event, and the place holds", () => {
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    readerOnR10(box.scroller);
    // scroll event at the offset it stood at, before the frame observes the root's new size.
    listTop += 400;
    expect(controlTop("r10")).toBe(680);
    fireEvent.scroll(box.scroller);
    expect(controlTop("r10"), "the scroll event left the change for a later observation").toBe(280);
    expect(box.scroller.scrollTop).toBe(700);
    box.resized();
    expect(controlTop("r10")).toBe(280);
    expect(box.scroller.scrollTop).toBe(700);
  } finally {
    box.unmount();
  }
});

function rowOf(id: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-row="${id}"]`);
  if (row === null) throw new Error(`${id} missing`);
  return row;
}

function controlOf(id: string): HTMLButtonElement {
  const control = rowOf(id).querySelector("button");
  if (control === null) throw new Error(`${id} button missing`);
  return control;
}

test("a row a host keeps holds its place across a commit that adds rows below it and shrinks a row above it", () => {
  heights = {
    get r3() {
      return document.querySelector('[data-row="r7"]') === null ? 1000 : 300;
    },
  };
  const view = render(<List rows={ids(6)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 800;
    expect(chosen()).toEqual({ id: "r3", via: "center" });
    anchor.current?.keepRow(rowOf("r5"));
    expect(chosen()).toEqual({ id: "r5", via: "kept" });
    const kept = viewportTop("r5");
    expect(kept).toBe(450);

    view.rerender(<List rows={ids(8)} scroller={scrollerRef} />);
    expect(viewportTop("r5")).toBe(kept);
    expect(scroller.scrollTop).toBe(100);
  } finally {
    view.unmount();
  }
});

test("a host keeps no row while the reader's focus is in one, and the focus moving into the list lets a kept row go", () => {
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    const focused = controlOf("r4");
    const other = controlOf("r6");
    focused.focus();
    anchor.current?.keepRow(rowOf("r8"));
    expect(chosen()).toEqual({ id: "r4", via: "focus" });
    focused.blur();
    expect(chosen()).toEqual({ id: "r7", via: "center" });

    anchor.current?.keepRow(rowOf("r8"));
    expect(chosen()).toEqual({ id: "r8", via: "kept" });
    other.focus();
    expect(chosen()).toEqual({ id: "r6", via: "focus" });
    other.blur();
    expect(chosen()).toEqual({ id: "r7", via: "center" });
  } finally {
    view.unmount();
  }
});

test("a host's keep leaves the place of the reader's focused control, which a cut above the control then keeps", () => {
  heights = { r3: 1000 };
  const box = drawInBox(ids(40));
  try {
    const focused = controlOf("r3");
    focused.focus();
    box.scroller.scrollTop = 1000;
    box.settle();
    const held = controlTop("r3");
    expect(held).toBe(180);

    anchor.current?.keepRow(rowOf("r2"));
    expect(chosen()).toEqual({ id: "r3", via: "focus" });

    heights = { r3: 200 };
    box.settle();
    expect(controlTop("r3")).toBe(held);

    box.rerender(["new", ...ids(40)]);
    expect(controlTop("r3")).toBe(held);
  } finally {
    box.unmount();
  }
});

test("an element a host keeps inside a row keeps its own place when the row's own content above it shrinks", () => {
  heights = { r3: 1000 };
  const box = drawInBox(ids(40), { ownsScrollAnchoring: true });
  try {
    const element = controlOf("r3");
    box.scroller.scrollTop = 1000;
    box.settle();
    anchor.current?.keepRow(rowOf("r3"), element);
    expect(chosen()).toEqual({ id: "r3", via: "kept" });
    expect(element).not.toHaveFocus();
    const kept = controlTop("r3");
    expect(kept).toBe(180);
    expect(viewportTop("r3")).toBe(-800);

    heights = { r3: 200 };
    box.settle();
    expect(controlTop("r3"), "the cut above the element the host keeps moved it").toBe(kept);
    expect(viewportTop("r3")).toBe(0);
    expect(box.scroller.scrollTop).toBe(200);

    box.rerender(["new", ...ids(40)]);
    expect(controlTop("r3")).toBe(kept);
    box.settle();
    expect(controlTop("r3")).toBe(kept);
  } finally {
    box.unmount();
  }
});

// instead; with no place kept, the growth above moved the row down by 100 px.
for (const { letGo, once } of [
  {
    letGo: () => fireEvent.keyDown(rowOf("r20")),
    once: "the reader presses a key inside the list",
  },
  { letGo: () => rowOf("r4").append(controlOf("r3")), once: "the element leaves the row" },
  {
    // user-event's hover sends no clientX/clientY of its own, and the pointer's place names the row.
    letGo: () => fireEvent.pointerMove(rowOf("r3"), { clientX: 20, clientY: 100 }),
    once: "the reader's hand moves onto the row",
  },
  {
    letGo: () => {
      controlOf("r3").focus();
      controlOf("r3").blur();
    },
    once: "the reader's focus moves onto the element and leaves the list",
  },
]) {
  test(`an element a host keeps inside a row is let go once ${once}, and the row's own top is kept`, () => {
    heights = { r3: 1000 };
    const box = drawInBox(ids(40), { ownsScrollAnchoring: true });
    try {
      box.scroller.scrollTop = 1000;
      box.settle();
      anchor.current?.keepRow(rowOf("r3"), controlOf("r3"));
      expect(controlTop("r3")).toBe(180);
      letGo();

      heights = { r2: 150, r3: 200 };
      box.settle();
      expect(viewportTop("r3"), `once ${once}, the row's own top was not kept`).toBe(-800);
      expect(box.scroller.scrollTop).toBe(1100);
    } finally {
      box.unmount();
    }
  });
}

test("keepRow(null) lets the row a host kept go, and leaves the reader's own place kept", () => {
  const view = render(<List ownsScrollAnchoring rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    anchor.current?.keepRow(rowOf("r3"));
    expect(chosen()).toEqual({ id: "r3", via: "kept" });
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("none");

    anchor.current?.keepRow(null);
    expect(chosen()).toBeNull();
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
    view.rerender(
      <List ownsScrollAnchoring rows={["a", "b", ...ids(12)]} scroller={scrollerRef} />
    );
    expect(scroller.scrollTop).toBe(0);

    // own move onto the row, at a point of the pointer's own, which user-event's hover cannot set.
    fireEvent.pointerOver(rowOf("r4"), { clientX: 20, clientY: 370 });
    fireEvent.pointerMove(rowOf("r4"), { clientX: 20, clientY: 370 });
    expect(chosen()).toEqual({ id: "r4", via: "pointer" });
    anchor.current?.keepRow(null);
    expect(chosen()).toEqual({ id: "r4", via: "pointer" });
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("none");
  } finally {
    view.unmount();
  }
});

test("a scroll the reader made lets the row a host kept go, and one that moved nothing leaves it", () => {
  const view = render(<List ownsScrollAnchoring rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    anchor.current?.keepRow(rowOf("r5"));
    // A scroll event at the offset the box stands at, which user-event has no form for.
    fireEvent.scroll(scroller);
    expect(chosen()).toEqual({ id: "r5", via: "kept" });

    // The reader turns the wheel over the box, which makes the scroll that follows theirs; user-event has no wheel.
    fireEvent.wheel(scroller, { deltaY: 150 });
    // has no form for.
    scroller.scrollTop = 250;
    fireEvent.scroll(scroller);
    expect(chosen()).toEqual({ id: "r8", via: "center" });
  } finally {
    view.unmount();
  }
});

test("a box the browser pulls back to its end keeps the row a host keeps, at the offset the pull-back left", () => {
  heights = { r3: 1000 };
  const box = drawInBox(ids(20));
  try {
    box.scroller.scrollTop = 1450;
    box.settle();
    anchor.current?.keepRow(rowOf("r18"));
    expect(chosen()).toEqual({ id: "r18", via: "kept" });
    expect(viewportTop("r18")).toBe(450);

    heights = { r3: 200 };
    box.settle();
    expect(box.scroller.scrollTop).toBe(650);
    expect(chosen()).toEqual({ id: "r18", via: "kept" });
    expect(viewportTop("r18")).toBe(450);

    heights = { r3: 1000 };
    box.settle();
    expect(viewportTop("r18")).toBe(450);
  } finally {
    box.unmount();
  }
});

test("a box the browser pulls back to its end keeps the element a host keeps inside a row, at the offset the pull-back left", () => {
  heights = { r3: 1000, r18: 200 };
  const box = drawInBox(ids(20));
  try {
    box.scroller.scrollTop = 1600;
    box.settle();
    anchor.current?.keepRow(rowOf("r18"), controlOf("r18"));
    expect(chosen()).toEqual({ id: "r18", via: "kept" });
    expect(viewportTop("r18")).toBe(300);
    const kept = controlTop("r18");
    expect(kept).toBe(480);

    heights = { r3: 200, r18: 200 };
    box.settle();
    expect(box.scroller.scrollTop).toBe(800);
    expect(chosen()).toEqual({ id: "r18", via: "kept" });
    expect(controlTop("r18")).toBe(kept);

    heights = { r3: 200, r18: 300 };
    box.settle();
    expect(
      controlTop("r18"),
      "after the pull-back, the growth above the element the host keeps moved it"
    ).toBe(kept);
    expect(viewportTop("r18")).toBe(200);
  } finally {
    box.unmount();
  }
});

test("the row a host keeps leaving the list lets its place go", () => {
  const view = render(<List ownsScrollAnchoring rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    scroller.scrollTop = 100;
    anchor.current?.keepRow(rowOf("r5"));
    expect(chosen()).toEqual({ id: "r5", via: "kept" });

    view.rerender(
      <List ownsScrollAnchoring rows={ids(12).filter((id) => id !== "r5")} scroller={scrollerRef} />
    );
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
  } finally {
    view.unmount();
  }
});

function rowsInView(): Record<string, number> {
  const seen: Record<string, number> = {};
  for (const row of rows()) {
    const { bottom, top } = row.getBoundingClientRect();
    if (bottom > 0 && top < VIEWPORT_HEIGHT) seen[row.getAttribute("data-row") ?? ""] = top;
  }
  return seen;
}

function scrollPastFocusedR70(
  box: { scroller: HTMLElement; settle: () => void },
  focused: HTMLElement,
  side: "above" | "below"
): string {
  box.scroller.scrollTop = 6200;
  box.settle();
  focused.focus();
  expect(controlTop("r70")).toBe(330);
  box.scroller.scrollTop = side === "below" ? 2900 : 6600;
  box.settle();
  expect(document.activeElement).toBe(focused);
  expect(viewportTop("r70")).toBe(side === "below" ? 650 : -3050);
  const middle = rowAtDepth(box.scroller.scrollTop + VIEWPORT_HEIGHT / 2 - listTop);
  if (middle === null) throw new Error("no row in the middle of the view");
  return middle.getAttribute("data-row") ?? "";
}

test("a cut of the focused row wholly below the view leaves the box and the rows in view where they were", () => {
  heights = { r70: 3000 };
  const box = drawInBox(ids(140));
  try {
    const control = controlOf("r70");
    const middle = scrollPastFocusedR70(box, control, "below");
    const scrolled = box.scroller.scrollTop;
    const seen = viewportTop(middle);
    expect(seen).toBe(300);

    heights = { r70: 200 };
    box.settle();
    expect(box.scroller.scrollTop).toBe(scrolled);
    expect(viewportTop(middle)).toBe(seen);
  } finally {
    box.unmount();
  }
});

test("a cut of the focused row wholly above the view, in a box the host takes over, leaves the rows in view where they were", () => {
  heights = { r70: 3000 };
  const box = drawInBox(ids(140), { ownsScrollAnchoring: true });
  try {
    const middle = scrollPastFocusedR70(box, rowOf("r70"), "above");
    const seen = viewportTop(middle);
    expect(seen).toBe(300);
    expect(box.scroller.style.getPropertyValue("overflow-anchor")).toBe("none");

    heights = { r70: 200 };
    box.settle();
    expect(viewportTop(middle)).toBe(seen);
  } finally {
    box.unmount();
  }
});

test("a row a commit draws between a focused row wholly outside the view and the view moves no row in view", () => {
  for (const side of ["below", "above"] as const) {
    heights = { r70: 3000 };
    const box = drawInBox(ids(140));
    try {
      const control = controlOf("r70");
      scrollPastFocusedR70(box, control, side);
      const seen = rowsInView();

      const next = ids(140);
      next.splice(side === "below" ? 69 : 70, 0, "new");
      box.rerender(next);
      expect(rowsInView(), `r70 ${side} the view`).toEqual(seen);
      box.settle();
      expect(rowsInView(), `r70 ${side} the view, once the frame has run`).toEqual(seen);
    } finally {
      box.unmount();
    }
  }
});

for (const then of [
  "the focus moves off the hold's control",
  "a turn of the wheel scrolls nothing",
] as const) {
  test(`after another hold scrolls the box in its frame's observations and ${then}, content above the view that grows moves no row in view`, () => {
    const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
    const [control, other] = [document.createElement("button"), document.createElement("button")];
    document.body.append(control, other);
    try {
      control.focus();
      box.scroller.scrollTop = 300;
      // The reader's scroll, reported by the box's own scroll event, which user-event has no form for.
      fireEvent.scroll(box.scroller);
      // hand's own move onto the row, which user-event's hover cannot set.
      fireEvent.pointerOver(rowOf("r10"), { clientX: 20, clientY: 260 });
      fireEvent.pointerMove(rowOf("r10"), { clientX: 20, clientY: 260 });
      expect(chosen()).toEqual({ id: "r10", via: "pointer" });
      expect(viewportTop("r10")).toBe(250);

      listTop += 400;
      box.scroller.scrollTop = 700;
      box.resized();
      expect(viewportTop("r10")).toBe(250);
      // The next frame reports that scroll with the box's own scroll event, which user-event has no form for.
      fireEvent.scroll(box.scroller);
      box.frameEnds();

      if (then === "the focus moves off the hold's control") {
        other.focus();
      } else {
        // A wheel turn over the box that scrolls nothing raises no scroll event, which user-event cannot leave out.
        fireEvent.wheel(box.scroller, { deltaY: 100 });
      }

      listTop += 300;
      box.resized();
      expect(
        viewportTop("r10"),
        `after ${then}, content above the view grew and moved the row in view`
      ).toBe(250);
      expect(box.scroller.scrollTop).toBe(1000);
    } finally {
      box.unmount();
      control.remove();
      other.remove();
    }
  });
}

test("a row moved from under a pointer resting where its last move left it keeps its place, and so does every row in view", () => {
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    const row = pointerRestsOnR10(box.scroller);
    const seen = rowsInView();

    listTop += 300;
    // cannot raise, ahead of the frame's resize observations.
    fireEvent.pointerOut(row, { clientX: 23, clientY: 263, relatedTarget: rowOf("r4") });
    fireEvent.pointerOver(rowOf("r4"), { clientX: 23, clientY: 263 });
    expect(viewportTop("r10"), "the boundary events read the growth as the hand moving").toBe(250);
    box.resized();
    expect(rowsInView(), "the growth above the rows moved the rows in view").toEqual(seen);
    expect(chosen()).toEqual({ id: "r10", via: "pointer" });
  } finally {
    box.unmount();
  }
});

test("a row moved under a pointer resting where its last move left it is no place of the reader's, and the row a host keeps stays", () => {
  listTop = 400;
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    box.scroller.scrollTop = 300;
    // no move of their own.
    fireEvent.pointerOver(rowOf("r1"), { clientX: 20, clientY: 120 });
    fireEvent.pointerMove(rowOf("r1"), { clientX: 20, clientY: 120 });
    fireEvent.pointerOut(rowOf("r1"), { clientX: 20, clientY: 60, relatedTarget: box.scroller });
    fireEvent.pointerMove(box.scroller, { clientX: 20, clientY: 60 });
    fireEvent.pointerMove(box.scroller, { clientX: 21, clientY: 61 });
    anchor.current?.keepRow(rowOf("r8"));
    expect(chosen()).toEqual({ id: "r8", via: "kept" });
    expect(viewportTop("r8")).toBe(450);

    listTop -= 100;
    // cannot raise, ahead of the frame's resize observations.
    fireEvent.pointerOver(rowOf("r2"), { clientX: 21, clientY: 61 });
    box.resized();
    expect(viewportTop("r8"), "the pointer's row took the host's place").toBe(450);
    expect(chosen()).toEqual({ id: "r8", via: "kept" });

    heights = { r5: 100 };
    box.resized();
    expect(viewportTop("r8")).toBe(450);
  } finally {
    box.unmount();
  }
});

test("before the pointer's first move, the boundary events the browser raises at the point it rests at record no place, and the row a host keeps stays", () => {
  listTop = 400;
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    box.scroller.scrollTop = 300;
    anchor.current?.keepRow(rowOf("r8"));
    expect(chosen()).toEqual({ id: "r8", via: "kept" });
    expect(viewportTop("r8")).toBe(450);

    listTop -= 100;
    // cannot raise, ahead of the frame's resize observations.
    fireEvent.pointerOver(rowOf("r2"), { clientX: 21, clientY: 61, relatedTarget: box.scroller });
    box.resized();
    expect(chosen(), "a pointerover at the resting pointer took its row for the reader's").toEqual({
      id: "r8",
      via: "kept",
    });
    expect(viewportTop("r8")).toBe(450);

    // comes at the point the pointer rests at, which user-event cannot raise.
    fireEvent.pointerOut(rowOf("r2"), { clientX: 21, clientY: 61, relatedTarget: box.scroller });
    expect(chosen(), "a pointerout at the resting pointer let the host's place go").toEqual({
      id: "r8",
      via: "kept",
    });

    heights = { r5: 2 * ROW_HEIGHT };
    box.resized();
    expect(viewportTop("r8"), "the growth of r5 moved the row the host keeps").toBe(450);
  } finally {
    box.unmount();
  }
});

test("a pull-back of the box to its end records nothing: a focused control a key let go stays let go", async () => {
  const user = userEvent.setup();
  heights = { r18: 200, r20: 350 };
  const box = drawInBox(ids(20), { ownsScrollAnchoring: true });
  try {
    box.scroller.scrollTop = 850;
    box.settle();
    const focused = controlOf("r18");
    focused.focus();
    expect(viewportTop("r18")).toBe(100);
    expect(controlTop("r18")).toBe(280);
    await user.keyboard("{Enter}");

    heights = { r18: 200 };
    box.settle();
    expect(box.scroller.scrollTop).toBe(650);
    expect(viewportTop("r18")).toBe(300);

    heights = { r18: 300 };
    box.settle();
    expect(viewportTop("r18"), "the pull-back took the control the key let go again").toBe(300);
    expect(controlTop("r18")).toBe(580);
  } finally {
    box.unmount();
  }
});

test("the browser's own anchoring scroll records nothing, and the box keeps its own anchoring", () => {
  listTop = 400;
  const view = render(<List ownsScrollAnchoring rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    scroller.scrollTop = 300;
    // rows: user-event's hover and unhover set no point, and send no move of their own.
    fireEvent.pointerOver(rowOf("r1"), { clientX: 20, clientY: 120 });
    fireEvent.pointerMove(rowOf("r1"), { clientX: 20, clientY: 120 });
    fireEvent.pointerOut(rowOf("r1"), { clientX: 20, clientY: 60, relatedTarget: scroller });
    fireEvent.pointerMove(scroller, { clientX: 20, clientY: 60 });
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");

    listTop -= 50;
    // cannot raise; then its anchoring's scroll and that scroll's event, which it has no form for.
    fireEvent.pointerOver(rowOf("r1"), { clientX: 20, clientY: 60 });
    scroller.scrollTop = 250;
    fireEvent.scroll(scroller);
    expect(
      scroller.style.getPropertyValue("overflow-anchor"),
      "the browser's own anchoring scroll took a place for the reader's"
    ).toBe("auto");
  } finally {
    view.unmount();
  }
});

test("a scroll another script made records nothing, and the row a host keeps stays kept where it left it", () => {
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    box.scroller.scrollTop = 100;
    anchor.current?.keepRow(rowOf("r8"));
    expect(viewportTop("r8")).toBe(350);
    listTop += 100;
    box.resized();
    expect(viewportTop("r8")).toBe(350);
    box.scroller.scrollTop = 260;
    // The next frame reports it with the box's own scroll event, which user-event has no form for.
    fireEvent.scroll(box.scroller);
    box.frameEnds();
    expect(chosen(), "another script's scroll let the host's place go").toEqual({
      id: "r8",
      via: "kept",
    });
    const seen = rowsInView();
    expect(seen.r8).toBe(290);

    listTop += 100;
    box.resized();
    expect(rowsInView(), "the growth above the rows moved the rows in view").toEqual(seen);
  } finally {
    box.unmount();
  }
});

test("a host's scroll of its box through the anchor records nothing at its event, and moves no window", async () => {
  const user = userEvent.setup();
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  try {
    box.scroller.scrollTop = 100;
    anchor.current?.keepRow(rowOf("r8"));
    await user.keyboard("{ArrowDown}");
    anchor.current?.scrollBox(60);
    expect(box.scroller.scrollTop).toBe(160);
    expect(window.scrollY, "the host's scroll of its box moved the window").toBe(0);
    // The next frame reports it with the box's own scroll event, which user-event has no form for.
    fireEvent.scroll(box.scroller);
    box.frameEnds();
    expect(chosen(), "the host's own scroll let the host's place go").toEqual({
      id: "r8",
      via: "kept",
    });
  } finally {
    box.unmount();
  }
});

test("a scroll another script made that leaves the kept row wholly outside the view lets content above the rows grow and moves nothing in view", () => {
  listTop = 1000;
  const box = drawFrameByFrame(ids(30), { ownsScrollAnchoring: true });
  const outside = document.createElement("button");
  document.body.append(outside);
  try {
    box.scroller.scrollTop = 1200;
    // The reader's scroll, reported by the box's own scroll event, which user-event has no form for.
    fireEvent.scroll(box.scroller);
    const control = controlOf("r10");
    control.focus();
    expect(controlTop("r10")).toBe(280);

    outside.focus();
    box.scroller.scrollTop = 0;
    // The next frame reports that scroll with the box's own scroll event, which user-event has no form for.
    fireEvent.scroll(box.scroller);
    box.frameEnds();
    expect(viewportTop("r1")).toBe(1000);

    listTop += 300;
    box.resized();
    expect(
      box.scroller.scrollTop,
      "content that grew below the view scrolled the box to a row the reader cannot see"
    ).toBe(0);
  } finally {
    box.unmount();
    outside.remove();
  }
});

function ListWithout({ bare, rows: drawn }: { bare: string; rows: string[] }): ReactNode {
  return (
    <div data-scroller="" ref={scrollerRef}>
      <ViewportAnchor
        group="data-group"
        item="data-row"
        ownsScrollAnchoring
        ref={anchor}
        scroller={scrollerRef}
      >
        {drawn.map((id) => (
          <div data-group="one" data-row={id} key={id} tabIndex={-1}>
            {id === bare ? id : <button type="button">{id}</button>}
          </div>
        ))}
      </ViewportAnchor>
    </div>
  );
}

test("a focusout because the focused node went records nothing, and the next commit keeps the place it left", () => {
  const view = render(<ListWithout bare="" rows={ids(30)} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 300;
    const control = controlOf("r10");
    control.focus();
    expect(viewportTop("r10")).toBe(250);

    // in the list, which user-event has no form for; then the commit that removes it.
    fireEvent.focusOut(control, { relatedTarget: null });
    view.rerender(<ListWithout bare="r10" rows={ids(30)} />);
    expect(document.activeElement).not.toBe(control);
    expect(viewportTop("r10")).toBe(250);

    view.rerender(<ListWithout bare="r10" rows={[...ids(10), "new", ...ids(20, 11)]} />);
    expect(viewportTop("r10"), "the focus's loss let the place go to the middle row").toBe(250);
    expect(chosen()).toEqual({ id: "r10", via: "kept" });
  } finally {
    view.unmount();
  }
});

test("while a place is kept in a named box, the anchor watches the content around its root at every depth", () => {
  const RealResizeObserver = globalThis.ResizeObserver;
  const watched = new Set<Element>();
  globalThis.ResizeObserver = class {
    disconnect() {
      watched.clear();
    }
    observe(target: Element) {
      watched.add(target);
    }
    unobserve(target: Element) {
      watched.delete(target);
    }
  } as unknown as typeof ResizeObserver;
  const view = render(
    <div data-scroller="" ref={scrollerRef}>
      <div data-content="">
        <section data-above="">Above the rows</section>
        <ViewportAnchor item="data-row" ownsScrollAnchoring ref={anchor} scroller={scrollerRef}>
          {ids(12).map((id) => (
            <div data-row={id} key={id}>
              {id}
            </div>
          ))}
        </ViewportAnchor>
        <section data-below="">Below the rows</section>
      </div>
      <footer data-foot="">At the box's foot</footer>
    </div>
  );
  try {
    const around = ["[data-content]", "[data-above]", "[data-below]", "[data-foot]"];
    const watching = (is: boolean) =>
      around.filter((selector) => {
        const element = document.querySelector(selector);
        if (element === null) throw new Error(`${selector} missing`);
        return watched.has(element) === is;
      });
    const root = document.querySelector("[data-above]")?.nextElementSibling ?? null;
    if (root === null) throw new Error("the anchor's root missing");
    expect(watching(true)).toEqual([]);

    // hand's own move onto the row, which user-event's hover cannot set.
    fireEvent.pointerOver(rowOf("r3"), { clientX: 20, clientY: 220 });
    fireEvent.pointerMove(rowOf("r3"), { clientX: 20, clientY: 220 });
    expect(watching(false), "content around the root left unwatched").toEqual([]);
    expect(watched.has(root)).toBe(true);

    // A pointerout to a relatedTarget outside the rows, at a place of the pointer's own, neither of which user-event's unhover can set.
    fireEvent.pointerOut(rowOf("r3"), { clientX: 20, clientY: 900, relatedTarget: document.body });
    expect(watching(true)).toEqual([]);
    expect(watched.has(root)).toBe(true);
  } finally {
    view.unmount();
    globalThis.ResizeObserver = RealResizeObserver;
  }
});

function drawObservingHeights(drawn: string[]) {
  const RealResizeObserver = globalThis.ResizeObserver;
  const observers: {
    callback: ResizeObserverCallback;
    heights: Map<Element, number>;
    observer: ResizeObserver;
  }[] = [];
  globalThis.ResizeObserver = class {
    readonly #heights = new Map<Element, number>();
    constructor(callback: ResizeObserverCallback) {
      observers.push({
        callback,
        heights: this.#heights,
        observer: this as unknown as ResizeObserver,
      });
    }
    disconnect() {
      this.#heights.clear();
    }
    observe(target: Element) {
      this.#heights.set(target, target.getBoundingClientRect().height);
    }
    unobserve(target: Element) {
      this.#heights.delete(target);
    }
  } as unknown as typeof ResizeObserver;
  const view = render(<List ownsScrollAnchoring rows={drawn} scroller={scrollerRef} />);
  const scroller = scrollerRef.current;
  if (scroller === null) throw new Error("scroller missing");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: VIEWPORT_HEIGHT });
  Object.defineProperty(scroller, "scrollHeight", {
    configurable: true,
    get: () => listTop + listHeight(),
  });
  return {
    resized: () => {
      for (const { callback, heights: watched, observer } of observers) {
        const changed: ResizeObserverEntry[] = [];
        for (const [target, height] of watched) {
          const now = target.getBoundingClientRect().height;
          if (now === height) continue;
          watched.set(target, now);
          changed.push({ target } as ResizeObserverEntry);
        }
        if (changed.length > 0) callback(changed, observer);
      }
    },
    scroller,
    unmount: () => {
      view.unmount();
      globalThis.ResizeObserver = RealResizeObserver;
    },
  };
}

test("a row above the kept place that grows while a row below shrinks by as much in the same frame leaves the place where it was", () => {
  heights = { r20: 2 * ROW_HEIGHT };
  const box = drawObservingHeights(ids(30));
  try {
    box.scroller.scrollTop = 300;
    const control = controlOf("r10");
    control.focus();
    expect(controlTop("r10")).toBe(280);

    heights = { r3: 2 * ROW_HEIGHT, r20: ROW_HEIGHT };
    box.resized();
    expect(controlTop("r10"), "the growth of r3 moved the focused control").toBe(280);
    expect(box.scroller.scrollTop).toBe(350);
  } finally {
    box.unmount();
  }
});

function buttonOf(id: string): HTMLElement {
  const button = document.querySelector<HTMLElement>(`[data-row="${id}"] button`);
  if (button === null) throw new Error(`${id} button missing`);
  return button;
}

function watchScrollsIntoView(): {
  restore: () => void;
  scrolled: { options: unknown; target: string }[];
} {
  const scrolled: { options: unknown; target: string }[] = [];
  const spy = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element,
    options?: unknown
  ) {
    const row = this.closest("[data-row]")?.getAttribute("data-row") ?? "no row";
    scrolled.push({ options, target: `${row} ${this.tagName.toLowerCase()}` });
  });
  return { restore: () => spy.mockRestore(), scrolled };
}

test("rows the host names as leaving let the focused row below them move up into their place, with no scroll", async () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    const focused = buttonOf("r6");
    focused.focus();
    const place = viewportTop("r3");
    expect(chosen()).toEqual({ id: "r6", via: "focus" });

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r5")).toBe(place);
    expect(viewportTop("r6")).toBe((place ?? 0) + ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
    expect(focused).toHaveFocus();
    expect(anchoringSeen.at(-1)).toBe("none");
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    view.unmount();
  }
});

test("rows the host names as leaving hold the browser's scroll anchoring off on the body too, while a dialog locks the page's scroll", async () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} />);
  document.body.style.overflow = "hidden";
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(window.scrollY).toBe(100);
    expect(document.body.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    await nextFrame();
    expect(document.body.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    document.body.style.removeProperty("overflow");
    view.unmount();
  }
});

function AnchorsAnyway({ by }: { by: number }): null {
  useLayoutEffect(() => {
    setScrollY(window.scrollY + by);
  }, [by]);
  return null;
}

test("a row the host names as leaving, taken from under the reader's hand, leaves the window where the press found it, though the browser moved it", () => {
  const going = (id: string) => id === "r6";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const place = viewportTop("r6");
    view.rerender(
      <List leaving={going} rows={ids(12).filter((id) => !going(id))}>
        <AnchorsAnyway by={-ROW_HEIGHT} />
      </List>
    );
    expect(window.scrollY).toBe(100);
    expect(viewportTop("r7")).toBe(place);
  } finally {
    view.unmount();
  }
});

test("a live update that takes rows away above the view keeps the rows in view where they were, with the browser's scroll anchoring left on", () => {
  const going = (id: string) => id === "r9";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(275);
    buttonOf("r8").focus();
    const inView = () => ["r6", "r7", "r8", "r9"].map((id) => viewportTop(id));
    const seen = inView();
    expect((viewportTop("r2") ?? 0) + ROW_HEIGHT).toBeLessThan(0);

    const updated = ids(12).filter((id) => id !== "r1" && id !== "r2");
    view.rerender(<List leaving={going} rows={updated} />);
    expect(inView()).toEqual(seen);
    expect(window.scrollY).toBe(275 - 2 * ROW_HEIGHT);
    expect(anchoringSeen.at(-1)).toBe("");
  } finally {
    view.unmount();
  }
});

test("the row the host names as leaving being the focused row itself turns the browser's scroll anchoring off for that commit", async () => {
  const going = (id: string) => id === "r6";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    expect(chosen()).toEqual({ id: "r6", via: "focus" });

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(window.scrollY).toBe(100);
    expect(anchoringSeen.at(-1)).toBe("none");
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    view.unmount();
  }
});

test("content above the list that shrinks in the commit in which named rows leave is made up for, and the row after them stands at their place", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List banner leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const place = viewportTop("r3");
    const before = viewportTop("r6") ?? 0;

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r5")).toBe(place);
    expect(viewportTop("r6")).toBe(before - 2 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100 - BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("a focused row named as leaving, taken in a commit in which content above the list shrinks, leaves the row after it standing at its place", () => {
  const going = (id: string) => id === "r6";
  const view = render(<List banner leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const place = viewportTop("r6");

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r7")).toBe(place);
    expect(window.scrollY).toBe(100 - BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("the last row, focused and named as leaving, taken in a commit in which content above the list shrinks, leaves the row before it where it stood", () => {
  const going = (id: string) => id === "r8";
  const view = render(<List banner leaving={going} rows={ids(8)} />);
  try {
    setScrollY(100);
    buttonOf("r8").focus();
    const stood = viewportTop("r7");

    view.rerender(<List leaving={going} rows={ids(7)} />);
    expect(viewportTop("r7")).toBe(stood);
    expect(window.scrollY).toBe(100 - BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("a focused row named as leaving, the last of its group, lets the next group's heading and rows move up into the place it and its heading held", () => {
  const going = (id: string) => id === "r5";
  const view = render(<List headings={["r5", "r6"]} leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r5").focus();
    const place = headingTop("r5");

    const kept = ids(12).filter((id) => !going(id));
    view.rerender(<List headings={["r6"]} leaving={going} rows={kept} />);
    expect(headingTop("r6")).toBe(place);
    expect(viewportTop("r6")).toBe((place ?? 0) + ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("content above the list that shrinks with no named row leaving above the focused row is compensated, and the rows in view stay", () => {
  const going = (id: string) => id === "r9";
  const view = render(<List banner leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const inView = () => ["r5", "r6", "r7"].map((id) => viewportTop(id));
    const seen = inView();

    view.rerender(<List leaving={going} rows={ids(12)} />);
    expect(inView()).toEqual(seen);
    expect(window.scrollY).toBe(100 - BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("content above the list that shrinks while named rows above the focused row stay is compensated, and the rows in view stay", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List banner leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const inView = () => ["r5", "r6", "r7"].map((id) => viewportTop(id));
    const seen = inView();

    view.rerender(<List leaving={going} rows={ids(12)} />);
    expect(inView()).toEqual(seen);
    expect(window.scrollY).toBe(100 - BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("content above the list that grows in the commit in which named rows leave is still compensated", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const before = viewportTop("r6") ?? 0;

    view.rerender(<List banner leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r6")).toBe(before - 2 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100 + BANNER_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("a row the host does not name, going in the same commit as a row it names, is still compensated", () => {
  const going = (id: string) => id === "r3";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r8").focus();
    const before = viewportTop("r8") ?? 0;

    const kept = ids(12).filter((id) => id !== "r3" && id !== "r5");
    view.rerender(<List leaving={going} rows={kept} />);
    expect(viewportTop("r8")).toBe(before - ROW_HEIGHT);
    expect(window.scrollY).toBe(100 - ROW_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("named rows that move to a group after the focused row, in a commit that no longer names them, let it move up all the same", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const place = viewportTop("r3");

    const moved = [...ids(12).filter((id) => !going(id)), "r3", "r4"];
    view.rerender(<List groups={{ r3: "later", r4: "later" }} rows={moved} />);
    expect(viewportTop("r5")).toBe(place);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("a group's heading that goes with the last named rows under it lets the focused row move up by its place too", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List headings={["r3", "r5"]} leaving={going} rows={ids(12)} />);
  try {
    setScrollY(100);
    buttonOf("r6").focus();
    const place = headingTop("r3");

    const kept = ids(12).filter((id) => !going(id));
    view.rerender(<List headings={["r5"]} leaving={going} rows={kept} />);
    expect(headingTop("r5")).toBe(place);
    expect(viewportTop("r5")).toBe((place ?? 0) + ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("rows the host names as arriving above the row at the list's centre move it down by their whole space, and the window does not scroll", () => {
  const coming = (id: string) => id.startsWith("new-");
  const view = render(<List headings={["r3"]} rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(chosen()).toEqual({ id: "r6", via: "center" });
    const above = viewportTop("r2");
    const heading = headingTop("r3") ?? 0;
    const before = viewportTop("r6") ?? 0;

    const unfolded = ["r1", "r2", "new-a", "new-b", "new-c", ...ids(10, 3)];
    view.rerender(<List arriving={coming} headings={["r3"]} rows={unfolded} />);
    expect(viewportTop("r2")).toBe(above);
    expect(headingTop("r3")).toBe(heading + 3 * ROW_HEIGHT);
    expect(viewportTop("r6")).toBe(before + 3 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("a row the host does not name, arriving above the centre row in the same commit as rows it names, is still made up for", () => {
  const coming = (id: string) => id.startsWith("new-");
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(chosen()).toEqual({ id: "r7", via: "center" });
    const above = viewportTop("r2");
    const before = viewportTop("r7") ?? 0;

    const updated = ["live", "r1", "r2", "new-a", "new-b", ...ids(10, 3)];
    view.rerender(<List arriving={coming} rows={updated} />);
    expect(viewportTop("r7")).toBe(before + 2 * ROW_HEIGHT);
    expect(viewportTop("r2")).toBe(above);
    expect(window.scrollY).toBe(100 + ROW_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("an item right after the last named rows that goes with them frees its space too, and the window does not scroll", () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} trailing={["r4"]} />);
  try {
    setScrollY(100);
    buttonOf("r7").focus();
    const place = viewportTop("r3");

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r5")).toBe(place);
    expect(viewportTop("r7")).toBe((place ?? 0) + 2 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("an item that comes into the list right after the rows the host names as arriving is not made up for either", () => {
  const coming = (id: string) => id.startsWith("new-");
  const view = render(<List headings={["r3"]} rows={ids(12)} />);
  try {
    setScrollY(100);
    expect(chosen()).toEqual({ id: "r6", via: "center" });
    const above = viewportTop("r2");
    const before = viewportTop("r6") ?? 0;

    const unfolded = ["r1", "r2", "new-a", "new-b", ...ids(10, 3)];
    view.rerender(
      <List arriving={coming} headings={["r3"]} rows={unfolded} trailing={["new-b"]} />
    );
    expect(viewportTop("r2")).toBe(above);
    expect(viewportTop("r6")).toBe(before + 3 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100);
  } finally {
    view.unmount();
  }
});

test("named rows that stood above the view free their whole space: the focused row moves up by all of it, ends in sight, and nothing scrolls", () => {
  const going = (id: string) => id === "r2" || id === "r7";
  const moves = watchScrollsIntoView();
  const view = render(<List leaving={going} rows={ids(12)} />);
  try {
    setScrollY(275);
    buttonOf("r8").focus();
    const before = viewportTop("r8") ?? 0;
    const inView = viewportTop("r5") ?? 0;
    expect((viewportTop("r2") ?? 0) + ROW_HEIGHT).toBeLessThan(0);

    view.rerender(<List leaving={going} rows={ids(12).filter((id) => !going(id))} />);
    expect(viewportTop("r5")).toBe(inView - ROW_HEIGHT);
    expect(viewportTop("r8")).toBe(before - 2 * ROW_HEIGHT);
    expect(before - 2 * ROW_HEIGHT).toBeGreaterThanOrEqual(0);
    expect(window.scrollY).toBe(275);
    expect(moves.scrolled).toEqual([]);
  } finally {
    view.unmount();
    moves.restore();
  }
});

test("a focused row the named rows leave partly in sight is scrolled by the exact cut, without root scroll padding", () => {
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 580, writable: true });
  const style = document.documentElement.style;
  const padding = style.scrollPaddingBottom;
  style.scrollPaddingBottom = "5rem";
  const going = (id: string) => id === "r2" || id === "r16";
  const moves = watchScrollsIntoView();
  const view = render(<List leaving={going} rows={ids(20)} />);
  try {
    setScrollY(255);
    buttonOf("r17").focus();
    const before = viewportTop("r17") ?? 0;
    const after = before - 2 * ROW_HEIGHT;
    expect(after).toBeLessThan(580);
    expect(after + ROW_HEIGHT).toBeGreaterThan(580);
    const cut = Math.ceil(after + ROW_HEIGHT - 580);

    view.rerender(<List leaving={going} rows={ids(20).filter((id) => !going(id))} />);
    expect(window.scrollY).toBe(255 + cut);
    expect((viewportTop("r17") ?? 0) + ROW_HEIGHT).toBe(580);
    expect(moves.scrolled).toEqual([]);
  } finally {
    style.scrollPaddingBottom = padding;
    view.unmount();
    moves.restore();
  }
});

function watchWindowScrolls(): number[] {
  const scrolls: number[] = [];
  const scrollBy = window.scrollBy;
  window.scrollBy = ((x: number | ScrollToOptions, y?: number) => {
    scrolls.push((typeof x === "number" ? y : x.top) ?? 0);
    scrollBy(x as number, y as number);
  }) as typeof window.scrollBy;
  return scrolls;
}

function LandsOn({ by, id }: { by: number; id: string }): null {
  useLayoutEffect(() => {
    buttonOf(id).focus();
    setScrollY(window.scrollY + by);
  }, [by, id]);
  return null;
}

function ShrinksAbove({ by }: { by: number }): null {
  useLayoutEffect(() => {
    listTop -= by;
  }, [by]);
  return null;
}

test("a focused control the anchor's own scroll of a fraction of a pixel takes past the view's bottom edge is brought whole into sight again", async () => {
  const user = userEvent.setup();
  const scrolls = watchWindowScrolls();
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(99.4);
    const row = document.querySelector<HTMLElement>('[data-row="r12"]');
    if (row === null) throw new Error("r12 missing");
    await user.hover(row);
    expect(chosen()).toEqual({ id: "r12", via: "pointer" });
    expect(buttonOf("r12").getBoundingClientRect().bottom).toBeCloseTo(VIEWPORT_HEIGHT + 0.6);

    view.rerender(
      <List rows={ids(12)}>
        <LandsOn by={1.33} id="r12" />
      </List>
    );
    expect(buttonOf("r12")).toHaveFocus();
    const { bottom, top } = buttonOf("r12").getBoundingClientRect();
    expect(top).toBeGreaterThanOrEqual(0);
    expect(bottom).toBeLessThanOrEqual(VIEWPORT_HEIGHT);
    expect(scrolls).toHaveLength(2);
    expect(scrolls[0]).toBeCloseTo(-1.33);
    expect(scrolls[1]).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a focused control in a commit in which the anchor does not scroll is left where it stands, partly in sight", async () => {
  const user = userEvent.setup();
  const going = (id: string) => id === "r13" || id === "r14";
  const scrolls = watchWindowScrolls();
  const view = render(<List leaving={going} rows={ids(14)} />);
  try {
    setScrollY(99.4);
    const row = document.querySelector<HTMLElement>('[data-row="r12"]');
    if (row === null) throw new Error("r12 missing");
    await user.hover(row);

    view.rerender(
      <List leaving={going} rows={ids(12)}>
        <LandsOn by={0} id="r12" />
      </List>
    );
    expect(buttonOf("r12")).toHaveFocus();
    expect(buttonOf("r12").getBoundingClientRect().bottom).toBeCloseTo(VIEWPORT_HEIGHT + 0.6);
    expect(scrolls).toEqual([]);
    expect(window.scrollY).toBe(99.4);
  } finally {
    view.unmount();
  }
});

test("a focused control wholly out of sight before the anchor's own scroll is left out of sight", () => {
  const scrolls = watchWindowScrolls();
  const view = render(<List rows={ids(14)} />);
  try {
    setScrollY(99.4);
    buttonOf("r14").focus();
    const before = buttonOf("r14").getBoundingClientRect().top;
    expect(before).toBeGreaterThan(VIEWPORT_HEIGHT);

    view.rerender(
      <List rows={ids(14)}>
        <ShrinksAbove by={1.33} />
      </List>
    );
    expect(scrolls).toHaveLength(1);
    expect(scrolls[0]).toBeCloseTo(-1.33);
    expect(buttonOf("r14").getBoundingClientRect().top).toBeCloseTo(before);
  } finally {
    view.unmount();
  }
});

test("a focused control partly in sight just before the anchor's own scroll is left where that scroll puts it", () => {
  const scrolls = watchWindowScrolls();
  const view = render(<List rows={ids(12)} />);
  try {
    setScrollY(95);
    buttonOf("r12").focus();
    expect(buttonOf("r12").getBoundingClientRect().bottom).toBe(VIEWPORT_HEIGHT + 5);

    view.rerender(
      <List rows={ids(12)}>
        <ShrinksAbove by={1.33} />
      </List>
    );
    expect(scrolls).toHaveLength(1);
    expect(scrolls[0]).toBeCloseTo(-1.33);
    expect(buttonOf("r12").getBoundingClientRect().bottom).toBeCloseTo(VIEWPORT_HEIGHT + 5);
  } finally {
    view.unmount();
  }
});

test("in a named box the kept place moves up with the focused row, and the next commit keeps the row there", async () => {
  const user = userEvent.setup();
  const going = (id: string) => id === "r3" || id === "r4";
  const kept = ids(12).filter((id) => !going(id));
  const view = render(<List leaving={going} rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.style.setProperty("overflow-anchor", "auto");
    scroller.scrollTop = 100;
    buttonOf("r6").focus();
    const row = document.querySelector<HTMLElement>('[data-row="r6"]');
    if (row === null) throw new Error("r6 missing");
    await user.hover(row);
    const place = viewportTop("r4");

    view.rerender(<List leaving={going} rows={kept} scroller={scrollerRef} />);
    expect(viewportTop("r6")).toBe(place);
    expect(scroller.scrollTop).toBe(100);
    expect(anchoringSeen.at(-1)).toBe("none");
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("none");

    view.rerender(<List leaving={going} rows={[...kept, "r13"]} scroller={scrollerRef} />);
    expect(viewportTop("r6")).toBe(place);
    expect(scroller.scrollTop).toBe(100);
    expect(anchoringSeen.at(-1)).toBe("auto");
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("auto");
  } finally {
    view.unmount();
  }
});

test("in a named box with no overflow-anchor of its own, the hold's release two frames after the press's commit leaves it none", async () => {
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    buttonOf("r6").focus();

    view.rerender(
      <List leaving={going} rows={ids(12).filter((id) => !going(id))} scroller={scrollerRef} />
    );
    expect(anchoringSeen.at(-1)).toBe("none");
    await nextFrame();
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("none");
    await nextFrame();
    expect(scroller.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    view.unmount();
  }
});

test("a resize after the rows a press took away have gone puts back no row under the pointer while the focus stood in another", () => {
  const sizes = installResizeObserver();
  const going = (id: string) => id === "r3" || id === "r4";
  const view = render(<List leaving={going} rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    // The pointer comes to rest on r8, 350 px down the box: the anchor keeps its place.
    const hovered = document.querySelector<HTMLElement>('[data-row="r8"]');
    if (hovered === null) throw new Error("r8 missing");
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 370 });
    const before = viewportTop("r8") ?? 0;
    buttonOf("r3").focus();

    view.rerender(
      <List leaving={going} rows={ids(12).filter((id) => !going(id))} scroller={scrollerRef} />
    );
    expect(viewportTop("r8")).toBe(before - 2 * ROW_HEIGHT);
    expect(scroller.scrollTop).toBe(100);
    sizes.resize();
    expect(viewportTop("r8")).toBe(before - 2 * ROW_HEIGHT);
    expect(scroller.scrollTop).toBe(100);
  } finally {
    view.unmount();
    sizes.restore();
  }
});

test("in a named box the kept place moves down with the row under the pointer as the rows a press brings in arrive, and the resize after the commit keeps it there", () => {
  const sizes = installResizeObserver();
  const coming = (id: string) => id.startsWith("new-");
  const view = render(<List rows={ids(12)} scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    // The pointer comes to rest on r8, 350 px down the box: the anchor keeps its place.
    const hovered = document.querySelector<HTMLElement>('[data-row="r8"]');
    if (hovered === null) throw new Error("r8 missing");
    fireEvent.pointerOver(hovered, { clientX: 20, clientY: 370 });
    expect(chosen()).toEqual({ id: "r8", via: "pointer" });
    const before = viewportTop("r8") ?? 0;

    const unfolded = ["r1", "r2", "new-a", "new-b", ...ids(10, 3)];
    view.rerender(<List arriving={coming} rows={unfolded} scroller={scrollerRef} />);
    expect(viewportTop("r8")).toBe(before + 2 * ROW_HEIGHT);
    expect(scroller.scrollTop).toBe(100);
    sizes.resize();
    expect(viewportTop("r8")).toBe(before + 2 * ROW_HEIGHT);
    expect(scroller.scrollTop).toBe(100);
  } finally {
    view.unmount();
    sizes.restore();
  }
});

function Controls({ chip, onTakeOff }: { chip: boolean; onTakeOff?: () => void }): ReactNode {
  const filter = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (!chip) filter.current?.focus();
  }, [chip]);
  return (
    <div data-control={CONTROL.controlRow} {...ARM_ON_PRESS}>
      <button ref={filter} type="button">
        Filter
      </button>
      {chip ? (
        <button onClick={onTakeOff} type="button">
          Remove Type: question filter
        </button>
      ) : null}
    </div>
  );
}

function Narrowed({ scroller }: { scroller?: RefObject<HTMLDivElement | null> }): ReactNode {
  const [narrowed, setNarrowed] = useState(true);
  return (
    <>
      <Controls chip={narrowed} onTakeOff={() => setNarrowed(false)} />
      <List rows={narrowed ? ids(9, 4) : ids(12)} scroller={scroller} />
    </>
  );
}

test("a press of the reader's in the control row above the list that draws rows back above the list's centre keeps that row where it stood, and the window does not scroll", async () => {
  const user = userEvent.setup();
  const view = render(<Narrowed />);
  try {
    setScrollY(100);
    const filter = screen.getByRole("button", { name: "Filter" });
    screen.getByRole("button", { name: "Remove Type: question filter" }).focus();
    const stood = filter.getBoundingClientRect().top;
    expect(chosen()).toEqual({ id: "r8", via: "center" });

    await user.keyboard("{Enter}");
    expect(viewportTop("r1")).toBeDefined();
    expect(filter).toHaveFocus();
    expect(filter.getBoundingClientRect().top).toBe(stood);
    expect(window.scrollY).toBe(100);
  } finally {
    disarm();
    view.unmount();
  }
});

test("a click in the control row that moves no focus, as WebKit's does, keeps that row where it stood while the narrowing it takes off draws rows back", () => {
  const view = render(<Narrowed />);
  try {
    setScrollY(100);
    const filter = screen.getByRole("button", { name: "Filter" });
    const chip = screen.getByRole("button", { name: "Remove Type: question filter" });
    expect(document.activeElement).toBe(document.body);
    const stood = filter.getBoundingClientRect().top;
    expect(chosen()).toEqual({ id: "r8", via: "center" });

    // the button it clicks.
    fireEvent.click(chip);
    expect(viewportTop("r1")).toBeDefined();
    expect(filter.getBoundingClientRect().top).toBe(stood);
    expect(window.scrollY).toBe(100);
  } finally {
    disarm();
    view.unmount();
  }
});

test("rows a live update draws above the list's centre while the focus rests in the control row are made up for, and the rows in view stay", () => {
  const page = (rows: string[]) => (
    <>
      <Controls chip />
      <List rows={rows} />
    </>
  );
  const view = render(page(ids(9, 4)));
  try {
    setScrollY(100);
    screen.getByRole("button", { name: "Filter" }).focus();
    const centre = viewportTop("r8");

    view.rerender(page(ids(12)));
    expect(viewportTop("r8")).toBe(centre);
    expect(window.scrollY).toBe(100 + 3 * ROW_HEIGHT);
  } finally {
    view.unmount();
  }
});

test("a press in a control row outside the box the rows scroll in leaves that box holding the row at its centre", async () => {
  const user = userEvent.setup();
  const view = render(<Narrowed scroller={scrollerRef} />);
  try {
    const scroller = scrollerRef.current;
    if (scroller === null) throw new Error("scroller missing");
    scroller.scrollTop = 100;
    screen.getByRole("button", { name: "Remove Type: question filter" }).focus();
    const centre = viewportTop("r8");

    await user.keyboard("{Enter}");
    expect(viewportTop("r8")).toBe(centre);
    expect(scroller.scrollTop).toBe(100 + 3 * ROW_HEIGHT);
    expect(window.scrollY).toBe(0);
  } finally {
    disarm();
    view.unmount();
  }
});

function NarrowedByControlRow(): ReactNode {
  const [narrowed, setNarrowed] = useState(true);
  return (
    <>
      <ControlRow
        chips={narrowed ? [{ label: "Type: question", remove: () => setNarrowed(false) }] : []}
        trigger={{
          children: () => null,
          count: narrowed ? 1 : 0,
          onOpenChange: () => undefined,
          open: false,
        }}
      />
      <List rows={narrowed ? ids(9, 4) : ids(12)} />
    </>
  );
}

const BAR_WIDTH = 1280;

async function expectChipsHandOff({
  moves: expected,
  scrolled,
}: {
  readonly moves: readonly number[];
  readonly scrolled: number;
}): Promise<void> {
  const user = userEvent.setup();
  const listBoxes = Element.prototype.getBoundingClientRect;
  let unmount: (() => void) | undefined;
  let restoreScrolls: (() => void) | undefined;
  const root = document.documentElement;
  const port = Object.getOwnPropertyDescriptor(root, "clientHeight");
  try {
    Element.prototype.getBoundingClientRect = function (this: Element) {
      const box = listBoxes.call(this);
      return this.closest(`[data-control="${CONTROL.controlRow}"]`) === null
        ? box
        : new DOMRect(box.x, box.y, BAR_WIDTH, box.height);
    };
    unmount = render(<NarrowedByControlRow />).unmount;
    Object.defineProperty(root, "clientHeight", { configurable: true, get: () => VIEWPORT_HEIGHT });
    const nativeScroll = spyOn(Element.prototype, "scrollIntoView");
    restoreScrolls = () => nativeScroll.mockRestore();
    const moves = watchWindowScrolls();

    const row = document.querySelector(`[data-control="${CONTROL.controlRow}"]`);
    const filter = screen.getByRole("button", { name: /^Filter\b/ });
    if (row === null) throw new Error("no control row is drawn");
    row.getBoundingClientRect = () => new DOMRect(0, 60 - window.scrollY, BAR_WIDTH, 104);
    filter.getBoundingClientRect = () => new DOMRect(0, 60 - window.scrollY, 100, 44);
    setScrollY(scrolled);
    screen.getByRole("button", { name: "Remove Type: question filter" }).focus();

    await user.keyboard("{Enter}");
    expect(filter).toHaveFocus();
    expect(nativeScroll).not.toHaveBeenCalled();
    expect<readonly number[]>(moves).toEqual(expected);
    expect(filter.getBoundingClientRect().top).toBe(0);
  } finally {
    restoreScrolls?.();
    if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
    else Object.defineProperty(root, "clientHeight", port);
    Element.prototype.getBoundingClientRect = listBoxes;
    disarm();
    unmount?.();
  }
}

test("the control row's chips hand-off shows its landing whole again after the anchor puts the row back where the commit found it", async () => {
  await expectChipsHandOff({
    moves: [-20, 20, -20],
    scrolled: 80,
  });
});

test("the control row's chips hand-off shows a landing wholly out of sight at its nearest edge, again after the anchor puts the row back", async () => {
  await expectChipsHandOff({
    moves: [-140, 140, -140],
    scrolled: 200,
  });
});

function GrowingRow({ answers, id }: { answers: readonly Promise<void>[]; id: string }): ReactNode {
  const [growth, setGrowth] = useState(0);
  useEffect(() => {
    let mounted = true;
    for (const answer of answers) {
      void answer.then(() => {
        if (mounted) setGrowth((value) => value + 1);
      });
    }
    return () => {
      mounted = false;
    };
  }, [answers]);
  return (
    <div data-group="one" data-growth={growth} data-row={id}>
      <button type="button">{id}</button>
    </div>
  );
}

function drawGrowingDocument({
  enabled,
  growing = "r1",
  ownsScrollAnchoring = "document",
  point = "button",
  scrollbar = 0,
}: {
  enabled?: () => boolean;
  growing?: string;
  ownsScrollAnchoring?: boolean | "document";
  point?: "button" | "textbox";
  scrollbar?: number;
} = {}) {
  const sizes = installResizeObserver();
  const answers = [Promise.withResolvers<void>(), Promise.withResolvers<void>()];
  const promises = answers.map(({ promise }) => promise);
  heights = {
    get [growing]() {
      return ROW_HEIGHT + Number(rowOf(growing).getAttribute("data-growth")) * 300;
    },
  };
  const page = document.documentElement;
  const extent = Object.getOwnPropertyDescriptor(page, "scrollHeight");
  const port = Object.getOwnPropertyDescriptor(page, "clientHeight");
  Object.defineProperty(page, "scrollHeight", {
    configurable: true,
    get: () => listTop + listHeight(),
  });
  Object.defineProperty(page, "clientHeight", {
    configurable: true,
    get: () => window.innerHeight - scrollbar,
  });
  const rules = [page, document.body].map((box) => ({
    box,
    priority: box.style.getPropertyPriority("overflow-anchor"),
    value: box.style.getPropertyValue("overflow-anchor"),
  }));
  const view = render(
    <ViewportAnchor
      enabled={enabled}
      group="data-group"
      item="data-row"
      ownsScrollAnchoring={ownsScrollAnchoring}
      ref={anchor}
    >
      {ids(30).map((id) =>
        id === growing ? (
          <GrowingRow answers={promises} id={id} key={id} />
        ) : (
          <div data-group="one" data-row={id} key={id}>
            {point === "textbox" ? (
              <textarea aria-label={id} />
            ) : (
              <button type="button">{id}</button>
            )}
          </div>
        )
      )}
    </ViewportAnchor>
  );
  const control = (id: string): HTMLElement => {
    const found = rowOf(id).querySelector<HTMLElement>(point === "textbox" ? "textarea" : "button");
    if (found === null) throw new Error(`${id} control missing`);
    return found;
  };
  return {
    control,
    grow: async () => {
      const answer = answers.shift();
      if (answer === undefined) throw new Error("no child answer left");
      await act(async () => {
        answer.resolve();
        await answer.promise;
      });
      sizes.resize(view.container.firstElementChild ?? undefined);
    },
    rules,
    sizes,
    unmount: () => {
      try {
        view.unmount();
        expect(sizes.live()).toBe(0);
        for (const { box, priority, value } of rules) {
          expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
          expect(box.style.getPropertyPriority("overflow-anchor")).toBe(priority);
        }
      } finally {
        sizes.restore();
        if (extent === undefined) Reflect.deleteProperty(page, "scrollHeight");
        else Object.defineProperty(page, "scrollHeight", extent);
        if (port === undefined) Reflect.deleteProperty(page, "clientHeight");
        else Object.defineProperty(page, "clientHeight", port);
      }
    },
  };
}

for (const point of ["button", "textbox"] as const) {
  for (const growing of ["r1", "r2"]) {
    test(`a document-scrolled focused ${point} stays at its reading point through child-only growth of the ${growing === "r1" ? "first" : "second"} card and after scrolling on`, async () => {
      const list = drawGrowingDocument({ growing, point });
      try {
        setScrollY(300);
        const focused = list.control("r10");
        focused.focus({ preventScroll: true });
        const top = focused.getBoundingClientRect().top;
        expect(top).toBe(280);
        const watched = list.sizes.observed().length;
        expect(watched).toBeLessThan(2 * ids(30).length);
        for (const { box } of list.rules) {
          expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
        }

        await list.grow();
        expect(rowOf(growing).getBoundingClientRect().height).toBe(ROW_HEIGHT + 300);
        expect(focused.getBoundingClientRect().top).toBe(top);
        expect(focused).toHaveFocus();
        expect(window.scrollY).toBe(600);
        // Another observation and the correction's own scroll event cannot compensate twice.
        list.sizes.resize();
        fireEvent.scroll(document);
        expect(window.scrollY).toBe(600);
        expect(list.sizes.observed()).toHaveLength(watched);

        // The reader scrolls before its event is delivered. An observation must not undo it.
        fireEvent.wheel(document, { deltaY: 500 });
        setScrollY(1100);
        list.sizes.resize();
        expect(window.scrollY).toBe(1100);
        fireEvent.scroll(document);
        const next = list.control("r20");
        next.focus({ preventScroll: true });
        expect(next.getBoundingClientRect().top).toBe(280);

        await list.grow();
        expect(next.getBoundingClientRect().top).toBe(280);
        expect(next).toHaveFocus();
        expect(window.scrollY).toBe(1400);
      } finally {
        list.unmount();
      }
    });
  }
}

test("a small scroll up from the true end of a page with a horizontal scrollbar stays the reader's, and the place they scrolled to is kept through a card's growth", async () => {
  const list = drawGrowingDocument({ scrollbar: 15 });
  try {
    setScrollY(1015);
    const control = list.control("r20");
    control.focus({ preventScroll: true });
    expect(control.getBoundingClientRect().top).toBe(65);

    // The reader's own scroll: a turn of the wheel up, which user-event has no form for.
    fireEvent.wheel(document, { deltaY: -10 });
    setScrollY(1005);
    list.sizes.resize();
    expect(window.scrollY).toBe(1005);
    expect(control.getBoundingClientRect().top).toBe(75);
    // no form for it.
    fireEvent.scroll(document);

    await list.grow();
    expect(control.getBoundingClientRect().top).toBe(75);
    expect(control).toHaveFocus();
    expect(window.scrollY).toBe(1305);
  } finally {
    list.unmount();
  }
});

for (const owns of [false, true] as const) {
  test(`document-scrolled rows keep native anchoring for asynchronous growth where the host takes ${owns ? "only a named box" : "nothing"} over`, async () => {
    const list = drawGrowingDocument({ ownsScrollAnchoring: owns });
    try {
      setScrollY(300);
      const control = list.control("r10");
      control.focus({ preventScroll: true });
      const top = control.getBoundingClientRect().top;
      await list.grow();
      expect(window.scrollY).toBe(300);
      expect(control.getBoundingClientRect().top).toBe(top + 300);
      expect(list.sizes.observed()).toHaveLength(1);
      for (const { box, value } of list.rules) {
        expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
      }
    } finally {
      list.unmount();
    }
  });
}

test("disabling for follow-latest releases a document reading point, and scrolling away starts a fresh hold", async () => {
  let enabled = true;
  const list = drawGrowingDocument({ enabled: () => enabled });
  try {
    setScrollY(300);
    const control = list.control("r10");
    control.focus({ preventScroll: true });
    enabled = false;
    await list.grow();
    expect(window.scrollY).toBe(300);
    expect(control.getBoundingClientRect().top).toBe(580);
    for (const { box, value } of list.rules) {
      expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
    }
    // Re-enabling after a deliberate scroll records the point now seen, not the old hold.
    enabled = true;
    fireEvent.wheel(document, { deltaY: 300 });
    setScrollY(600);
    fireEvent.scroll(document);
    expect(control.getBoundingClientRect().top).toBe(280);
    await list.grow();
    expect(control.getBoundingClientRect().top).toBe(280);
    expect(window.scrollY).toBe(900);
  } finally {
    list.unmount();
  }
});

test("another keeper's document claim releases ownership until the reader focuses a row again", async () => {
  const list = drawGrowingDocument();
  let ended = 0;
  const release = claimBox(document.documentElement, () => {
    ended += 1;
  });
  try {
    setScrollY(300);
    list.control("r10").focus({ preventScroll: true });
    expect(ended).toBe(1);
    const claimed = claimBox(document.documentElement, () => {
      ended += 1;
    });
    try {
      await list.grow();
      expect(window.scrollY).toBe(300);
      for (const { box, value } of list.rules) {
        expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
      }
      list.control("r9").focus({ preventScroll: true });
      expect(ended).toBe(2);
      const top = list.control("r9").getBoundingClientRect().top;
      await list.grow();
      expect(list.control("r9").getBoundingClientRect().top).toBe(top);
      expect(window.scrollY).toBe(600);
    } finally {
      claimed();
    }
  } finally {
    release();
    list.unmount();
  }
});

test("an initially disabled document owner neither holds a focused place nor takes another keeper's claim", async () => {
  let enabled = false;
  let ended = 0;
  const list = drawGrowingDocument({ enabled: () => enabled });
  const release = claimBox(document.documentElement, () => {
    ended += 1;
  });
  try {
    setScrollY(300);
    list.control("r10").focus({ preventScroll: true });
    await list.grow();
    expect(ended).toBe(0);
    expect(window.scrollY).toBe(300);
    expect(list.sizes.observed()).toHaveLength(1);
    for (const { box, value } of list.rules) {
      expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
    }

    enabled = true;
    list.control("r9").focus({ preventScroll: true });
    expect(ended).toBe(1);
    const top = list.control("r9").getBoundingClientRect().top;
    await list.grow();
    expect(list.control("r9").getBoundingClientRect().top).toBe(top);
    expect(window.scrollY).toBe(600);
  } finally {
    release();
    list.unmount();
  }
});

test("a host that takes only its box over and answers enabled false keeps the row under the pointer through a commit of its own, and a row above it that grows then moves it not", () => {
  const box = drawFrameByFrame(ids(30), { enabled: () => false, ownsScrollAnchoring: true });
  try {
    pointerRestsOnR10(box.scroller);
    expect(box.scroller.style.getPropertyValue("overflow-anchor")).toBe("none");

    box.rerender(ids(30));
    heights = { r5: 2 * ROW_HEIGHT };
    box.resized();
    expect(viewportTop("r10"), "the growth of r5 moved the row under the pointer").toBe(250);
    expect(box.scroller.scrollTop).toBe(350);
  } finally {
    box.unmount();
  }
});

test("document ownership keeps press-driven removals and insertions through resize, and restores native rules on unmount", () => {
  const sizes = installResizeObserver();
  const rules = [document.documentElement, document.body].map((box) => ({
    box,
    priority: box.style.getPropertyPriority("overflow-anchor"),
    value: box.style.getPropertyValue("overflow-anchor"),
  }));
  const going = (id: string) => id === "r3" || id === "r4";
  const kept = ids(12).filter((id) => !going(id));
  const view = render(<List leaving={going} ownsScrollAnchoring="document" rows={ids(12)} />);
  try {
    setScrollY(100);
    controlOf("r6").focus({ preventScroll: true });
    const top = viewportTop("r6") ?? 0;
    view.rerender(<List leaving={going} ownsScrollAnchoring="document" rows={kept} />);
    sizes.resize();
    expect(viewportTop("r6")).toBe(top - 2 * ROW_HEIGHT);
    expect(window.scrollY).toBe(100);

    view.rerender(
      <List
        arriving={(id) => id.startsWith("new-")}
        ownsScrollAnchoring="document"
        rows={["new-a", "new-b", ...kept]}
      />
    );
    sizes.resize();
    expect(viewportTop("r6")).toBe(top);
    expect(window.scrollY).toBe(100);
    for (const { box } of rules) {
      expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
    }
  } finally {
    view.unmount();
    sizes.restore();
  }
  for (const { box, priority, value } of rules) {
    expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
    expect(box.style.getPropertyPriority("overflow-anchor")).toBe(priority);
  }
});

function drawInColumn(
  ownsScrollAnchoring: boolean | "document",
  answers: readonly Promise<void>[] = []
) {
  const listRoot = createRef<HTMLElement>();
  const carrier: RefObject<HTMLElement | null> = {
    get current() {
      return listRoot.current === null ? null : whatScrolls(listRoot.current);
    },
  };
  const draw = (rows: readonly string[]) => (
    <div data-scroller="" ref={scrollerRef} style={{ overflowY: "auto" }}>
      <ViewportAnchor
        group="data-group"
        item="data-row"
        ownsScrollAnchoring={ownsScrollAnchoring}
        ref={anchor}
        rootRef={listRoot}
        scroller={carrier}
      >
        {rows.map((id) =>
          id === "r1" ? (
            <GrowingRow answers={answers} id={id} key={id} />
          ) : (
            <div data-group="one" data-row={id} key={id}>
              <button type="button">{id}</button>
            </div>
          )
        )}
      </ViewportAnchor>
    </div>
  );
  const view = render(draw(ids(10)));
  const column = scrollerRef.current;
  if (column === null) throw new Error("column missing");
  let offset = 0;
  Object.defineProperty(column, "clientHeight", { configurable: true, value: VIEWPORT_HEIGHT });
  Object.defineProperty(column, "scrollHeight", {
    configurable: true,
    get: () => listTop + listHeight(),
  });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => offset,
    set: (next: number) => {
      offset = Math.max(0, Math.min(next, column.scrollHeight - column.clientHeight));
    },
  });
  return {
    carrier,
    column,
    listRoot,
    redraw: (rows: readonly string[]) => view.rerender(draw(rows)),
    unmount: () => view.unmount(),
  };
}

test("a place kept while the window carried the rows is carried to the column they come to overflow, and the window does not move", async () => {
  const sizes = installResizeObserver();
  const answer = Promise.withResolvers<void>();
  heights = {
    get r1() {
      return ROW_HEIGHT + Number(rowOf("r1").getAttribute("data-growth")) * 300;
    },
  };
  const { carrier, column, listRoot, unmount } = drawInColumn("document", [answer.promise]);
  try {
    expect(carrier.current).toBeNull();
    const control = controlOf("r10");
    control.focus({ preventScroll: true });
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("none");

    await act(async () => {
      answer.resolve();
      await answer.promise;
    });
    expect(carrier.current).toBe(column);
    sizes.resize(listRoot.current ?? undefined);
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(control).toHaveFocus();
    expect(column.scrollTop).toBe(300);
    expect(window.scrollY).toBe(0);
    expect(column.style.getPropertyValue("overflow-anchor")).toBe("none");
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    unmount();
    sizes.restore();
  }
});

test("a focused control kept through a list commit that makes the rows overflow their column stays in place through a card's own growth after it, and only the column scrolls", async () => {
  const sizes = installResizeObserver();
  const answer = Promise.withResolvers<void>();
  heights = {
    get r1() {
      return ROW_HEIGHT + Number(rowOf("r1").getAttribute("data-growth")) * 300;
    },
  };
  const { carrier, column, listRoot, redraw, unmount } = drawInColumn("document", [answer.promise]);
  const anchoring = () => ({
    body: document.body.style.getPropertyValue("overflow-anchor"),
    column: column.style.getPropertyValue("overflow-anchor"),
    page: document.documentElement.style.getPropertyValue("overflow-anchor"),
  });
  try {
    expect(carrier.current).toBeNull();
    const control = controlOf("r10");
    control.focus({ preventScroll: true });
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(anchoring()).toEqual({ body: "none", column: "", page: "none" });

    redraw(["new-a", "new-b", ...ids(10)]);
    expect(carrier.current).toBe(column);
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(column.scrollTop).toBe(100);
    expect(window.scrollY).toBe(0);
    expect(anchoring()).toEqual({ body: "", column: "none", page: "" });

    await act(async () => {
      answer.resolve();
      await answer.promise;
    });
    sizes.resize(listRoot.current ?? undefined);
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(control).toHaveFocus();
    expect(column.scrollTop).toBe(400);
    expect(window.scrollY).toBe(0);
    expect(anchoring()).toEqual({ body: "", column: "none", page: "" });
  } finally {
    unmount();
    sizes.restore();
  }
});

test("a host that takes only its box over lets its place go when the window comes to carry the rows, and never takes the document over", () => {
  const sizes = installResizeObserver();
  listTop = 400;
  const { carrier, column, listRoot, unmount } = drawInColumn(true);
  try {
    expect(carrier.current).toBe(column);
    column.scrollTop = 300;
    // form for.
    fireEvent.scroll(column);
    const control = controlOf("r10");
    control.focus({ preventScroll: true });
    expect(control.getBoundingClientRect().top).toBe(580);
    expect(column.style.getPropertyValue("overflow-anchor")).toBe("none");

    listTop = 100;
    column.scrollTop = 0;
    expect(carrier.current).toBeNull();
    sizes.resize(listRoot.current ?? undefined);
    expect(window.scrollY).toBe(0);
    expect(column.style.getPropertyValue("overflow-anchor")).toBe("");
    expect(document.documentElement.style.getPropertyValue("overflow-anchor")).toBe("");
    expect(document.body.style.getPropertyValue("overflow-anchor")).toBe("");
  } finally {
    unmount();
    sizes.restore();
  }
});
