import { afterEach, expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { type LayoutColumns, reorder, useTableLayout } from "./table-layout";

test("a dropped column lands immediately before the one it was dropped on", () => {
  const order = ["select", "key", "title", "status", "epic"];
  expect(reorder(order, "epic", "title")).toEqual(["select", "key", "epic", "title", "status"]);
  expect(reorder(order, "key", "epic")).toEqual(["select", "title", "status", "key", "epic"]);
  expect(order).toEqual(["select", "key", "title", "status", "epic"]);
});

test("a column dropped on itself, or on one the order does not hold, stays where it is", () => {
  const order = ["select", "key", "title"];
  expect(reorder(order, "title", "title")).toEqual(order);
  expect(reorder(order, "title", "claim")).toEqual(order);
  expect(reorder(order, "claim", "title")).toEqual(order);
});

/** A table laid out as the priorities table is: a 76 px place and a title pinned, the title the
 *  column that gives up width and the one that fills a desktop's box, beside a column the reader
 *  shows only when they ask for it, so the two pinned ones are all it shows. */
const PINNED: LayoutColumns = {
  fills: "title",
  hiddenByDefault: { owner: false },
  ids: ["order", "title", "owner"],
  minimums: { order: 76, owner: 108, title: 180 },
  pins: {
    flexible: "title",
    phone: { columns: ["order", "title"], flexibleMin: 180, share: 1, widths: {} },
    wide: { columns: ["order", "title"], share: 0.6 },
  },
  rowAttribute: "data-line",
  sizes: { order: 76, owner: 112, title: 420 },
};

/** The key the layout keeps the reader's widths under, which a row saves widths to first. */
const KEY = "layout";

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
  localStorage.clear();
});

/** `PINNED` laid out in a box `width` px wide, which the unit DOM measures as none unless told,
 *  with the options a caller gives the layout, if any. */
function laidOut(width: number, options?: { phone: boolean }) {
  const box = document.createElement("div");
  box.getBoundingClientRect = () => new DOMRect(0, 0, width, 600);
  document.body.append(box);
  const hook = renderHook(() => useTableLayout(KEY, PINNED, options));
  act(() => hook.result.current.attachBox(box));
  cleanups.push(() => {
    hook.unmount();
    box.remove();
  });
  return hook.result;
}

// INFRA-7684 (plan D3): a box under 640 px is a desktop's where the columns the reader shows fit
// it, so a reader who shows the place and the title alone gets a desktop's layout at 390 px. A
// phone's window is a phone's whatever fits: the caller says so (`phone`), and draws no edge there.
test("a phone's window lays out a phone's box where the shown columns fit it, and another window a desktop's", () => {
  expect(laidOut(390, { phone: true }).current.responsive.compact).toBe(true);
  for (const cleanup of cleanups.splice(0)) cleanup();
  expect(laidOut(390).current.responsive.compact).toBe(false);
});

// A phone draws no width the reader saved on a desktop, since it draws no edge to set one by: the
// place stands at its own 76 px and the title takes the rest of the box, whatever widths were
// saved for them, which stay saved for the desktop.
test("on a phone the pinned columns take the box at their own widths, and the saved widths stay saved", () => {
  localStorage.setItem(KEY, JSON.stringify({ sizing: { order: 300, title: 200 } }));
  const layout = laidOut(390, { phone: true });
  expect(layout.current.responsive.sizing).toMatchObject({ order: 76, title: 390 - 76 });
  expect(layout.current.responsive.pinned).toEqual(["order", "title"]);
  expect(layout.current.sizing).toEqual({ order: 300, title: 200 });
  expect(JSON.parse(localStorage.getItem(KEY) ?? "{}").sizing).toEqual({ order: 300, title: 200 });
});

// The flexible column takes the whole room the other pinned ones leave on a phone, though the
// reader saved it narrower than that room.
test("on a phone a flexible column saved narrower than the room takes the whole of it", () => {
  localStorage.setItem(KEY, JSON.stringify({ sizing: { title: 200 } }));
  const layout = laidOut(390, { phone: true });
  expect(layout.current.responsive.sizing).toMatchObject({ order: 76, title: 390 - 76 });
  expect(layout.current.sizing).toEqual({ title: 200 });
});
