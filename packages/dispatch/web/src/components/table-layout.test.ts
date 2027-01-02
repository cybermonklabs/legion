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

const FITTED: LayoutColumns = {
  ...HEADED,
  fits: { key: {} },
  minimums: { ...HEADED.minimums, key: 0 },
};

interface Drawn {
  readonly broken?: Readonly<Record<string, number>>;
  readonly columns?: LayoutColumns;
  readonly hidden?: readonly string[];
  readonly values?: Readonly<Record<string, number>>;
}

function drawTable(
  boxWidth: number,
  needs: Readonly<Record<string, number>>,
  { broken = {}, columns = HEADED, hidden = [], values = {} }: Drawn = {}
) {
  const shown = columns.ids.filter((id) => !hidden.includes(id));
  const cells = (tag: "td" | "th") =>
    shown.map((id) => `<${tag} data-column="${id}"><span>${id}</span></${tag}>`).join("");
  const box = document.createElement("div");
  box.innerHTML = `<table><thead><tr>${cells("th")}</tr></thead><tbody><tr data-row="1">${cells("td")}</tr></tbody></table>`;
  document.body.append(box);
  for (const heading of box.querySelectorAll("th"))
    Object.defineProperty(heading, "offsetWidth", { value: 1 });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const cell = this.parentElement?.closest<HTMLElement>("th, td");
    const headings = this.getAttribute("style")?.includes("min-content")
      ? { ...needs, ...broken }
      : needs;
    const need = (cell?.tagName === "TD" ? values : headings)[cell?.dataset.column ?? ""];
    return new DOMRect(0, 0, this === box ? boxWidth : need, 40);
  });
  const view = renderHook(() => useTableLayout(`headed-${boxWidth}`, columns));
  act(() => {
    view.result.current.setVisibility(Object.fromEntries(hidden.map((id) => [id, false])));
    view.result.current.attachBox(box);
  });
  return {
    box,
    drawn: () => view.result.current.responsive,
    [Symbol.dispose]() {
      view.unmount();
      rect.mockRestore();
      box.remove();
      localStorage.clear();
    },
  };
}

function widthsFor(boxWidth: number, needs: Readonly<Record<string, number>>, drawn?: Drawn) {
  using table = drawTable(boxWidth, needs, drawn);
  const { compact, sizing } = table.drawn();
  return { compact, sizing };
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

test("the line's pixel goes to the last pinned column that is shown, in both forms", () => {
  const needs = { count: 90, key: 120, owner: 112, title: 130 };
  expect(widthsFor(1000, needs, { hidden: ["title"] }).sizing).toMatchObject({ key: 121 });
  expect(widthsFor(390, needs, { hidden: ["title"] }).sizing).toMatchObject({ key: 121 });
  const long = { columns: FITTED, hidden: ["title"], values: { key: 130 } };
  expect(widthsFor(1000, needs, long).sizing).toMatchObject({ key: 131 });
});

test("a long value gives up what the next pinned column needs to stay, down to its column's own size", () => {
  const pins = HEADED.pins && { ...HEADED.pins, breaks: "key" };
  const pinnedFor = (
    title: number,
    columns: LayoutColumns = { ...FITTED, pins },
    hidden: readonly string[] = []
  ) => {
    const needs = { count: 76, key: 60, owner: 112, title };
    using table = drawTable(640, needs, { columns, hidden, values: { key: 200 } });
    const { pinned, sizing } = table.drawn();
    return { key: sizing.key, pinned };
  };
  const both = ["key", "title"];
  expect(pinnedFor(180), "both have room").toEqual({ key: 200, pinned: both });
  expect(pinnedFor(200), "the title is 16 px short").toEqual({ key: 184, pinned: both });
  expect(pinnedFor(280), "the key is at its size").toEqual({ key: 104, pinned: both });
  expect(pinnedFor(281), "no room for both").toEqual({ key: 201, pinned: ["key"] });
  expect(pinnedFor(200, FITTED), "a value that may not break").toEqual({
    key: 201,
    pinned: ["key"],
  });
  const three = ["key", "owner", "title"];
  const wide = pins && { ...pins, wide: { ...pins.wide, columns: three } };
  expect(
    pinnedFor(180, { ...FITTED, pins: wide }, ["owner"]),
    "a hidden column takes no room"
  ).toEqual({ key: 200, pinned: three });
});

test("a heading that is narrower in the form for a phone does not choose the form, a long value does", () => {
  const form = (boxWidth: number, heading: number, value: number) =>
    widthsFor(
      boxWidth,
      { count: 76, key: heading, owner: 112, title: 130 },
      { columns: FITTED, values: { key: value } }
    ).compact;
  const boxes = Array.from({ length: 32 }, (_, at) => 640 - at * 10);
  expect(
    boxes.filter((box) => form(box, 60, 50) !== form(box, 100, 50)),
    "the boxes in which a heading drawn 60 px wide asks for the other form than one of 100 px"
  ).toEqual([]);
  expect([form(500, 60, 50), form(500, 60, 200)]).toEqual([false, true]);
  expect(form(400, 60, 0), "a column without a value still counts in the choice").toBe(true);
});

test("a fitted column keeps its heading in one row, another column may break it into lines", () => {
  const needs = { count: 90, key: 120, owner: 112, title: 130 };
  const drawn = { broken: { count: 60, key: 80 }, columns: FITTED, values: { key: 50 } };
  expect(widthsFor(1000, needs, drawn).sizing).toMatchObject({ count: 76, key: 120 });
  expect(widthsFor(390, needs, drawn).sizing).toMatchObject({ count: 76, key: 120 });
});

test("a heading that is drawn anew is measured anew, in a table without a fitted column too", async () => {
  const needs = { count: 90, key: 120, owner: 112, title: 130 };
  using table = drawTable(1000, needs);
  expect(table.drawn().sizing).toMatchObject({ count: 90, title: 678 });
  needs.count = 110;
  await act(async () => {
    table.box.querySelector('th[data-column="count"] span')?.append(" ▲");
  });
  expect(table.drawn().sizing).toMatchObject({ count: 110, title: 658 });
});
