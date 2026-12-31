import { expect, spyOn, test } from "bun:test";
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

const HEADED: LayoutColumns = {
  fills: "title",
  hiddenByDefault: {},
  ids: ["key", "title", "owner", "count"],
  minimums: { count: 76, key: 96, owner: 108, title: 140 },
  pins: {
    flexible: "title",
    phone: { columns: ["key", "title"], flexibleMin: 140, share: 1, widths: { key: 88 } },
    wide: { columns: ["key", "title"], share: 0.6 },
  },
  rowAttribute: "data-row",
  sizes: { count: 76, key: 104, owner: 112, title: 420 },
};

function widthsFor(boxWidth: number, needs: Readonly<Record<string, number>>) {
  const box = document.createElement("div");
  box.innerHTML = `<table><thead><tr>${HEADED.ids
    .map((id) => `<th data-column="${id}"><span>${id}</span></th>`)
    .join("")}</tr></thead></table>`;
  document.body.append(box);
  for (const heading of box.querySelectorAll("th"))
    Object.defineProperty(heading, "offsetWidth", { value: 1 });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const heading = this.parentElement?.closest("th")?.dataset.column;
    return new DOMRect(0, 0, this === box ? boxWidth : needs[heading ?? ""], 40);
  });
  const view = renderHook(() => useTableLayout(`headed-${boxWidth}`, HEADED));
  try {
    act(() => view.result.current.attachBox(box));
    const { compact, sizing } = view.result.current.responsive;
    return { compact, sizing };
  } finally {
    view.unmount();
    rect.mockRestore();
    box.remove();
  }
}

test("each column is at least as wide as its heading needs, the one that gives the room and those of a phone too", () => {
  const needs = { count: 90, key: 120, owner: 60, title: 130 };
  expect(widthsFor(1000, needs)).toEqual({
    compact: false,
    sizing: { count: 90, key: 120, owner: 112, title: 678 },
  });
  expect(widthsFor(700, { ...needs, title: 400 })).toEqual({
    compact: false,
    sizing: { count: 90, key: 121, owner: 112, title: 400 },
  });
  expect(widthsFor(390, needs)).toEqual({
    compact: true,
    sizing: { count: 90, key: 120, owner: 112, title: 270 },
  });
  expect(widthsFor(280, { ...needs, title: 200 })).toEqual({
    compact: true,
    sizing: { count: 90, key: 120, owner: 112, title: 201 },
  });
});

test("the last pinned column has room for its divider, a column that is no longer pinned has none", () => {
  const needs = { count: 90, key: 120, owner: 112, title: 300 };
  expect(widthsFor(1000, needs).sizing).toMatchObject({ key: 120, title: 678 });
  expect(widthsFor(690, needs).sizing).toMatchObject({ key: 121, title: 367 });
  expect(widthsFor(390, { ...needs, title: 280 }).sizing).toMatchObject({ key: 120, title: 281 });
});
