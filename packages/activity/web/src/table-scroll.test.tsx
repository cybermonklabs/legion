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

/** The lines above the table and the classes of the table's own box. */
function shown(container: HTMLElement) {
  const box = container.querySelector("table")?.parentElement;
  return {
    lines: [...container.querySelectorAll("p")].map((line) => line.textContent),
    lineBeforeBox: box?.previousElementSibling?.textContent ?? null,
    boxClasses: box?.className.split(" ") ?? [],
  };
}

test("a table wider than its box scrolls inside it, under a line that gives its number of columns", () => {
  withBoxWidth(390, () => {
    const view = render(createElement(TableScroll, null, table(6)));
    const narrow = shown(view.container);
    expect(narrow.boxClasses).toContain("overflow-x-auto");
    expect(narrow.lines).toEqual(["The table scrolls sideways: it has 6 columns."]);
    expect(narrow.lineBeforeBox).toBe(scrollLine(6));
    view.unmount();
  });
});

test("a table that fits its box, even exactly, shows no line", () => {
  // The stub lays out table(6)'s seven header cells 700 pixels wide.
  withBoxWidth(700, () => {
    const view = render(createElement(TableScroll, null, table(6)));
    expect(shown(view.container).lines).toEqual([]);
    view.unmount();
  });
});

test("the line follows the box's width and the table's columns", () => {
  withBoxWidth(800, (resize) => {
    const view = render(createElement(TableScroll, null, table(6)));
    expect(shown(view.container).lines).toEqual([]);
    resize(390);
    expect(shown(view.container).lines).toEqual([scrollLine(6)]);
    view.rerender(createElement(TableScroll, null, table(9)));
    expect(shown(view.container).lines).toEqual([scrollLine(9)]);
    resize(1000);
    expect(shown(view.container).lines).toEqual([]);
    view.unmount();
  });
});
