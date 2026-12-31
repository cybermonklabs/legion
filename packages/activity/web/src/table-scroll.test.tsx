import { expect, test } from "bun:test";
import { createElement, type ReactNode } from "react";
import { registerDom } from "../test/dom";
import { withBoxWidth } from "../test/layout";
import { scrollLine, TableScroll } from "./table-scroll";

const { render } = await registerDom("http://activity.test/");

/**
 * A table of `columns` columns whose header has two rows: "Time" spans both, "Values" spans the
 * other columns, and the second row names each of those. Its last row has one cell.
 */
function table(columns: number) {
  const values: ReactNode[] = Array.from({ length: columns - 1 }, (_, index) =>
    createElement("th", { key: index }, `Value ${index + 1}`)
  );
  return createElement(
    "table",
    null,
    createElement(
      "thead",
      null,
      createElement(
        "tr",
        null,
        createElement("th", { rowSpan: 2 }, "Time"),
        createElement("th", { colSpan: columns - 1 }, "Values")
      ),
      createElement("tr", null, values)
    ),
    createElement("tbody", null, createElement("tr", null, createElement("td", null, "1")))
  );
}

const label = "Fixture values by time";

/** A table of `columns` columns in a scroll box named `label`. */
const boxed = (columns: number) => createElement(TableScroll, { label, children: table(columns) });

/**
 * The lines above the table, the classes of the table's own box, and what the keyboard and a
 * screen reader get from the box: its role (a section is a region only when it has a name), name,
 * tab order and the text that describes it.
 */
function shown(container: HTMLElement) {
  const box = container.querySelector("table")?.parentElement;
  const describedBy = box?.getAttribute("aria-describedby") ?? null;
  const name = box?.getAttribute("aria-label") ?? null;
  return {
    lines: [...container.querySelectorAll("p")].map((line) => line.textContent),
    lineBeforeBox: box?.previousElementSibling?.textContent ?? null,
    boxClasses: box?.className.split(" ") ?? [],
    region: {
      role:
        box?.getAttribute("role") ??
        (box?.tagName === "SECTION" && name !== null ? "region" : null),
      name,
      tabIndex: box?.getAttribute("tabindex") ?? null,
      description:
        describedBy === null
          ? null
          : ([...container.querySelectorAll("[id]")].find((node) => node.id === describedBy)
              ?.textContent ?? ""),
    },
  };
}

/** A box whose table fits is no region and no tab stop. */
const plainBox = { role: null, name: null, tabIndex: null, description: null };

/** A box whose table scrolls is a named region in the tab order, described by its line. */
const scrollRegion = (columns: number) => ({
  role: "region",
  name: label,
  tabIndex: "0",
  description: scrollLine(columns),
});

test("a table wider than its box scrolls inside it, under a line that gives its number of columns", () => {
  withBoxWidth(390, () => {
    const view = render(boxed(6));
    const narrow = shown(view.container);
    expect(narrow.boxClasses).toContain("overflow-x-auto");
    expect(narrow.lines).toEqual(["The table scrolls sideways: it has 6 columns."]);
    expect(narrow.lineBeforeBox).toBe(scrollLine(6));
    view.unmount();
  });
});

test("a box whose table scrolls is a named region that the keyboard reaches, described by its line", () => {
  withBoxWidth(390, () => {
    const view = render(boxed(6));
    expect(shown(view.container).region).toEqual({
      role: "region",
      name: "Fixture values by time",
      tabIndex: "0",
      description: "The table scrolls sideways: it has 6 columns.",
    });
    view.unmount();
  });
});

test("a table that fits its box, even exactly, shows no line, and its box is no region or tab stop", () => {
  // The stub lays out table(6)'s seven header cells 700 pixels wide.
  withBoxWidth(700, () => {
    const view = render(boxed(6));
    expect(shown(view.container).lines).toEqual([]);
    expect(shown(view.container).region).toEqual(plainBox);
    view.unmount();
  });
});

test("the line and the region follow the box's width and the table's columns", () => {
  withBoxWidth(800, (resize) => {
    const view = render(boxed(6));
    expect(shown(view.container).lines).toEqual([]);
    const mounted = view.container.querySelector("table");
    expect(mounted).not.toBeNull();
    resize(390);
    expect(shown(view.container).lines).toEqual([scrollLine(6)]);
    expect(shown(view.container).region).toEqual(scrollRegion(6));
    // The box becomes a region in place: its table is the same element, not mounted again.
    expect(view.container.querySelector("table")).toBe(mounted);
    view.rerender(boxed(9));
    expect(shown(view.container).lines).toEqual([scrollLine(9)]);
    expect(shown(view.container).region).toEqual(scrollRegion(9));
    resize(1000);
    expect(shown(view.container).lines).toEqual([]);
    expect(shown(view.container).region).toEqual(plainBox);
    view.unmount();
  });
});

test("the line follows the table's own width when its box keeps its width", () => {
  withBoxWidth(800, (_resize, resizeTables) => {
    const view = render(boxed(6));
    expect(shown(view.container).lines).toEqual([]);
    // Only the table grows, as when its content changes without a new render.
    resizeTables(150);
    expect(shown(view.container).lines).toEqual([scrollLine(6)]);
    resizeTables(100);
    expect(shown(view.container).lines).toEqual([]);
    view.unmount();
  });
});
