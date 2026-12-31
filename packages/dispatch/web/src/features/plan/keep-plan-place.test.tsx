import { afterEach, expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { useKeepPlanPlace } from "./keep-plan-place";

const ROW = 60;

const HEADER = 200;

let clear = (): void => {};
afterEach(() => clear());

function panelWith(rows: number, wordsDrawn = true) {
  const sizes = installResizeObserver();
  let scroll = 0;
  let header = HEADER;
  let shown = true;
  const heights = Array.from({ length: rows }, () => ROW);
  const scroller = document.createElement("main");
  scroller.style.overflowY = "auto";
  const panel = document.createElement("div");
  const plan = document.createElement("section");
  panel.append(plan);
  scroller.append(panel);
  document.body.append(scroller);
  Object.defineProperties(scroller, {
    clientHeight: { get: () => 800 },
    scrollHeight: { get: () => 5_000 },
    scrollTop: {
      get: () => scroll,
      set: (value: number) => {
        scroll = Math.max(0, value);
      },
    },
  });
  const above = (count: number) => heights.slice(0, count).reduce((sum, height) => sum + height, 0);
  const lay = (element: Element, top: () => number, height: () => number) => {
    element.getBoundingClientRect = () =>
      shown ? new DOMRect(0, top() - scroll, 800, height()) : new DOMRect();
    element.getClientRects = () =>
      (shown && element.isConnected ? [element.getBoundingClientRect()] : []) as never;
  };
  lay(
    panel,
    () => header,
    () => above(heights.length) + 2_000
  );
  lay(
    plan,
    () => header + above(heights.length),
    () => 2_000
  );
  const drawRow = (at: number) => {
    const row = document.createElement("div");
    row.setAttribute("data-view-requirement", `r${at}`);
    lay(
      row,
      () => header + above(at),
      () => heights[at] ?? 0
    );
    plan.before(row);
    return row;
  };
  const drawn = heights.map((_, at) => drawRow(at));
  const hook = renderHook(({ read }) => useKeepPlanPlace(plan, read), {
    initialProps: { read: wordsDrawn },
  });
  clear = () => {
    hook.unmount();
    sizes.restore();
    document.body.replaceChildren();
    clear = () => {};
  };
  return {
    addRow: () => {
      heights.push(ROW);
      drawn.push(drawRow(heights.length - 1));
      sizes.resize(panel);
    },
    draw: () => hook.rerender({ read: true }),
    growHeader: (by: number) => {
      header += by;
      sizes.resize(panel);
    },
    growRow: (at: number, by: number) => {
      heights[at] = (heights[at] ?? 0) + by;
      sizes.resize(panel);
    },
    planTop: () => plan.getBoundingClientRect().top,
    removeRows: () => {
      heights.length = 0;
      for (const row of drawn.splice(0)) row.remove();
      sizes.resize(panel);
    },
    rowTop: (at: number) => drawn[at]?.getBoundingClientRect().top,
    scrollQuietly: (to: number) => {
      scroll = to;
    },
    scrollTo: (to: number) => {
      scroll = to;
      scroller.dispatchEvent(new Event("scroll"));
    },
    scrolled: () => scroll,
    show: (next: boolean) => {
      shown = next;
      sizes.resize(panel);
    },
  };
}

test("requirements that come over a plan the reader sees leave the plan where it stands, at the top of the page and further down", () => {
  for (const from of [0, 700]) {
    const page = panelWith(0);
    page.scrollTo(from);
    const stood = page.planTop();
    page.addRow();
    page.addRow();
    expect(page.planTop(), `from ${from}`).toBe(stood);
    page.removeRows();
    expect(page.planTop(), `from ${from}, once they are gone again`).toBe(stood);
    clear();
  }
});

test("the scroll event of the page's own move leaves the plan the one that is kept", () => {
  const page = panelWith(0);
  const stood = page.planTop();
  page.addRow();
  page.scrollTo(page.scrolled());
  page.growRow(0, 40);
  page.addRow();
  expect(page.planTop()).toBe(stood);
});

test("nothing is moved for requirements that came before the plan's words", () => {
  const page = panelWith(0, false);
  page.addRow();
  expect(page.scrolled()).toBe(0);
  page.draw();
  page.growHeader(0);
  expect(page.scrolled()).toBe(0);
});

test("a reader of the requirements keeps the one they see first while others grow above and below it", () => {
  const page = panelWith(3);
  page.scrollTo(HEADER + ROW + 10);
  const stood = page.rowTop(1);
  page.growRow(0, 40);
  expect(page.rowTop(1)).toBe(stood);
  const scrolled = page.scrolled();
  page.growRow(2, 40);
  expect(page.scrolled(), "a row below the reader moved the page").toBe(scrolled);
});

test("what changes outside the view moves nothing", () => {
  const page = panelWith(1);
  page.growHeader(48);
  expect(page.scrolled()).toBe(0);
});

test("a scroll whose event has not come yet stands, and what comes after it is kept from there", () => {
  const page = panelWith(1);
  page.scrollTo(HEADER + ROW + 100);
  page.scrollQuietly(900);
  page.growRow(0, 40);
  expect(page.scrolled()).toBe(900);
  page.growRow(0, 40);
  expect(page.scrolled()).toBe(940);
});

test("a view that is hidden, changes and is shown again moves nothing", () => {
  const page = panelWith(1);
  page.scrollTo(HEADER + ROW + 100);
  page.show(false);
  page.growRow(0, 40);
  page.show(true);
  expect(page.scrolled()).toBe(HEADER + ROW + 100);
});
