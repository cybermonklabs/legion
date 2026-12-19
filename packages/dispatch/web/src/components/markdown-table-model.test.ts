import { beforeAll, expect, test } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/testing";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";

import {
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../features/refs/markdown-engine";
import { loadMarkdownTableModel, MarkdownTableFrames } from "./MarkdownTableFrame";
import {
  type ParsedMarkdownTable,
  readMarkdownTable,
  readTableColumns,
} from "./markdown-table-cells";
import { domTableFrameHost, frameTableElement } from "./markdown-table-dom-host";
import {
  createMarkdownTableModel,
  LIST_FILTER_LIMIT,
  markdownTableModelsBuilt,
} from "./markdown-table-model";
import { EMPTY_TABLE_VIEW, type MarkdownTableViewState, nextSort } from "./markdown-table-state";

let engine: MarkdownEngine;

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadMarkdownTableModel()]);
  const ready = loadedEngine();
  if (ready === undefined) throw new Error("the Markdown engine did not load");
  engine = ready;
});

/** The first table of `markdown`, as the engine parses a post. */
function tableOf(markdown: string): ProseMirrorNode {
  const table = engine.parse(markdown, "space", "text")?.firstChild;
  if (table === null || table === undefined || table.type.name !== "table") {
    throw new Error(`no table in ${markdown}`);
  }
  return table;
}

/** A GFM table of `headers` over `rows`. */
function gfm(headers: readonly string[], rows: readonly (readonly string[])[]): string {
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  return [line(headers), line(headers.map(() => "---")), ...rows.map(line)].join("\n");
}

/** What a model built over `parsed` shows under `view`. */
function modelOf(parsed: ParsedMarkdownTable, view: Partial<MarkdownTableViewState> = {}) {
  return createMarkdownTableModel()({
    onFiltersChange: () => {},
    parsed,
    view: { ...EMPTY_TABLE_VIEW, ...view },
  });
}

/** The mixed values of the seeded table's sort column, twice over. */
const MIXED = ["item-1075", "item-998", "10", "9", "", "apple", "Banana"];

test("lazy model per table", async () => {
  const user = userEvent.setup();
  const holder = document.createElement("div");
  holder.className = "dispatch-markdown";
  document.body.append(holder);
  const markdown = gfm(
    ["Name", "Kind"],
    Array.from({ length: 20 }, (_, row) => [`row ${row}`, row % 2 === 0 ? "even" : "odd"])
  );
  const run = crypto.randomUUID();
  const hosts = Array.from({ length: 20 }, (_, index) => {
    const node = tableOf(markdown);
    const painted = document.createElement("div");
    painted.append(
      engine.serializer.serializeFragment(node.type.schema.topNodeType.create(null, node).content, {
        document,
      })
    );
    holder.append(painted);
    const table = painted.querySelector("table");
    if (table === null) throw new Error("the engine painted no table");
    return domTableFrameHost(frameTableElement(table), {
      columns: readTableColumns(node),
      id: `${run}-${index}`,
      ownsScrollStop: true,
      readTable: () => readMarkdownTable(node),
      revision: 0,
      stateKey: `lazy-${run}-${index}`,
    });
  });
  const before = markdownTableModelsBuilt();
  const view = render(createElement(MarkdownTableFrames, { hosts }));
  try {
    expect(markdownTableModelsBuilt() - before).toBe(0);

    const [first, second] = hosts;
    if (first === undefined || second === undefined) throw new Error("no frames drawn");
    await user.click(within(first.bar).getByRole("button", { name: "Columns" }));
    await user.click(screen.getByRole("button", { name: "Make Name wider" }));
    expect(first.colgroup.children).toHaveLength(2);
    expect(markdownTableModelsBuilt() - before).toBe(0);

    await user.click(
      within(first.headers[0]?.controls ?? first.frame).getByRole("button", {
        name: "Sort by Name",
      })
    );
    expect(markdownTableModelsBuilt() - before).toBe(1);

    await user.click(within(second.bar).getByRole("button", { name: "Search and filter" }));
    expect(within(second.bar).getByRole("searchbox", { name: "Search this table" })).toHaveFocus();
    expect(markdownTableModelsBuilt() - before).toBe(2);
  } finally {
    view.unmount();
    holder.remove();
  }
});

test("the sort cycles A to Z, Z to A, then the order of the document, numbers as numbers and empty cells last", () => {
  const parsed = readMarkdownTable(
    tableOf(
      gfm(
        ["Value"],
        [...MIXED, ...MIXED].map((value) => [value === "" ? " " : value])
      )
    )
  );
  expect(parsed.rows.map((row) => row.cells[0])).toEqual([...MIXED, ...MIXED]);

  const ascending = nextSort(null, "Value");
  expect(ascending).toEqual({ column: "Value", desc: false });
  // Each value's two rows keep the order of the document, the empty cells too.
  expect(modelOf(parsed, { sort: ascending }).order).toEqual([
    3, 10, 2, 9, 5, 12, 6, 13, 1, 8, 0, 7, 4, 11,
  ]);
  expect(
    modelOf(parsed, { sort: ascending }).order.map((index) => parsed.rows[index]?.cells[0])
  ).toEqual([
    "9",
    "9",
    "10",
    "10",
    "apple",
    "apple",
    "Banana",
    "Banana",
    "item-998",
    "item-998",
    "item-1075",
    "item-1075",
    "",
    "",
  ]);

  const descending = nextSort(ascending, "Value");
  expect(descending).toEqual({ column: "Value", desc: true });
  expect(
    modelOf(parsed, { sort: descending }).order.map((index) => parsed.rows[index]?.cells[0])
  ).toEqual([
    "item-1075",
    "item-1075",
    "item-998",
    "item-998",
    "Banana",
    "Banana",
    "apple",
    "apple",
    "10",
    "10",
    "9",
    "9",
    "",
    "",
  ]);
  expect(modelOf(parsed, { sort: descending }).order.slice(-2)).toEqual([4, 11]);

  const third = nextSort(descending, "Value");
  expect(third).toBeNull();
  expect(modelOf(parsed, { sort: third }).order).toEqual([...parsed.rows.keys()]);

  // A press on another column sorts by it alone, from A to Z.
  expect(nextSort(descending, "Other")).toEqual({ column: "Other", desc: false });
});

test("the search keeps the rows holding every word typed, in any cell and any case", () => {
  const parsed = readMarkdownTable(
    tableOf(
      gfm(
        ["Root", "Status"],
        [
          ["Alpha harness", "red"],
          ["Alpha", "blue"],
          ["Beta", "red alert"],
          ["alphabet", "Red"],
        ]
      )
    )
  );
  expect(modelOf(parsed, { search: "ALPHA RED" }).order).toEqual([0, 3]);
  expect(modelOf(parsed, { search: "  beta   " }).order).toEqual([2]);
  expect(modelOf(parsed, { search: "red", sort: { column: "Root", desc: false } }).order).toEqual([
    0, 3, 2,
  ]);
  // The search and a filter intersect.
  expect(
    modelOf(parsed, { filters: new Map([["Status", ["red"]]]), search: "ALPHA" }).order
  ).toEqual([0]);
});

test("a column of 20 values takes a list filter with each value's count, and one of 21 a text filter", () => {
  const rows = Array.from({ length: LIST_FILTER_LIMIT + 1 }, (_, row) => [
    // 20 values, the first of them twice.
    `kind ${row === LIST_FILTER_LIMIT ? 0 : row}`,
    // 21 values.
    `Item ${row + 1}`,
  ]);
  const parsed = readMarkdownTable(tableOf(gfm(["Kind", "Item"], rows)));
  const model = modelOf(parsed);

  const kind = model.columns.get("Kind");
  const item = model.columns.get("Item");
  expect(kind?.columnDef.meta?.text).toBeUndefined();
  expect(item?.columnDef.meta?.text).toBe(true);
  expect(model.counts.get("Kind")?.size).toBe(LIST_FILTER_LIMIT);
  expect(model.counts.get("Kind")?.get("kind 0")).toBe(2);
  expect(model.counts.get("Kind")?.get("kind 7")).toBe(1);
  expect(model.counts.get("Item")?.size).toBe(LIST_FILTER_LIMIT + 1);

  // A list filter keeps the rows holding a value picked; the counts stay those of every row.
  const picked = modelOf(parsed, { filters: new Map([["Kind", ["kind 0", "kind 3"]]]) });
  expect(picked.order).toEqual([0, 3, 20]);
  expect(picked.counts.get("Kind")?.get("kind 7")).toBe(1);

  // A filter keeps the kind it was made with while it is on, whatever the column's values.
  const listOnText = modelOf(parsed, { filters: new Map([["Item", ["Item 2"]]]) });
  expect(listOnText.columns.get("Item")?.columnDef.meta).toBeUndefined();
  expect(listOnText.order).toEqual([1]);
});

test("a text filter keeps the rows whose cell holds its text, case ignored", () => {
  const rows = Array.from({ length: LIST_FILTER_LIMIT + 1 }, (_, row) => [`Item ${row + 1}`]);
  const parsed = readMarkdownTable(tableOf(gfm(["Item"], rows)));
  expect(modelOf(parsed, { filters: new Map([["Item", "ITEM 1"]]) }).order).toEqual([
    0, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18,
  ]);
  expect(modelOf(parsed, { filters: new Map([["Item", "m 2"]]) }).order).toEqual([1, 19, 20]);
});

// A column's key is its header's words, so a header named after a member of `Object.prototype`
// reads that member nowhere: no filter is on, a column of more values than `LIST_FILTER_LIMIT`
// takes a text filter, and each column sorts and filters its own cells.
test("a header named constructor, __proto__, toString or hasOwnProperty sorts and filters its own column", () => {
  const keys = ["constructor", "__proto__", "toString", "hasOwnProperty"];
  // 21 values in each column, from v20 in the first row down to v0 in the last.
  const parsed = readMarkdownTable(
    tableOf(
      gfm(
        ["constructor", "\\_\\_proto\\_\\_", "toString", "hasOwnProperty"],
        Array.from({ length: LIST_FILTER_LIMIT + 1 }, (_, row) =>
          keys.map(() => `v${LIST_FILTER_LIMIT - row}`)
        )
      )
    )
  );
  expect(parsed.columns.map((column) => column.key)).toEqual(keys);
  const documentOrder = [...parsed.rows.keys()];
  const model = modelOf(parsed);
  expect(model.order).toEqual(documentOrder);
  for (const key of keys) {
    const column = model.columns.get(key);
    expect(column?.getFilterValue(), key).toBeUndefined();
    expect(column?.columnDef.meta?.text, key).toBe(true);
    expect(modelOf(parsed, { sort: { column: key, desc: false } }).order, key).toEqual(
      [...documentOrder].reverse()
    );
    expect(modelOf(parsed, { filters: new Map([[key, "V20"]]) }).order, key).toEqual([0]);
  }
});

test("a cell reads without its marks, a Dispatch reference as its address and any other link as its words", () => {
  const parsed = readMarkdownTable(
    tableOf(
      [
        "| Cell | Name | Name |  |",
        "| --- | :-: | --: | :-- |",
        "| **Bold** and _slanted_ `code` ~~gone~~ | a | b | c |",
        "| see dispatch://INFRA-12 now | a | b | c |",
        "| [the spec](dispatch://INFRA-12/spec) | a | b | c |",
        "| [docs](https://example.com/docs) | a | b | c |",
        "| [**bold** words](dispatch://INFRA-7) and a \\| pipe | a | b | c |",
      ].join("\n")
    )
  );
  expect(parsed.columns).toEqual([
    { key: "Cell", label: "Cell" },
    { key: "Name", label: "Name" },
    { key: "Name#2", label: "Name" },
    { key: "#4", label: "Column 4" },
  ]);
  expect(parsed.rows.map((row) => row.cells[0])).toEqual([
    "Bold and slanted code gone",
    "see INFRA-12 now",
    "INFRA-12/spec",
    "docs",
    "INFRA-7 and a | pipe",
  ]);
  expect(parsed.rows.map((row) => row.index)).toEqual([0, 1, 2, 3, 4]);
});
