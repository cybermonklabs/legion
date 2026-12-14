import { afterEach, expect, test } from "bun:test";
import type {
  ColumnDef,
  ColumnFiltersState,
  ColumnOrderState,
  SortingState,
} from "@tanstack/react-table";
// biome-ignore lint/style/noRestrictedImports: a header's drag is HTML drag events and an edge's a mouse press, move and release on the document, which user-event has no form for; and a click that moves no focus, as Safari's pointer click does
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { ColumnsMenu } from "./ColumnsMenu";
import { DataTable, DataTableCells, useDataTable } from "./DataTable";
import { type LayoutColumns, type TableLayoutModel, useTableLayout } from "./table-layout";

/** A row of the table: nothing but its id, which every column shows. */
interface Line {
  readonly id: string;
}

const LINES: Line[] = [{ id: "l1" }, { id: "l2" }];

const NO_COUNTS: ReadonlyMap<string, number> = new Map();

/** The key the table keeps its layout under, which the rows read back. */
const LAYOUT_KEY = "menu";

/** A column of the table whose header is `header`: it sorts, resizes and hides unless `extra`
 *  says otherwise, and filters nothing. */
function column(id: string, header: string, extra: Partial<ColumnDef<Line>> = {}): ColumnDef<Line> {
  return { accessorFn: (row) => row.id, enableColumnFilter: false, header, id, ...extra };
}

/** Every order the menu's Move items handed the layout, in the order they were handed. */
const ordersSet: ColumnOrderState[] = [];

/** The table with its Columns menu, as a page draws both: the layout the menu writes through is
 *  the table's own, its `setOrder` recorded (`ordersSet`). The view the menu must leave alone -
 *  the sort, the filters and the reader's visibility - is written out under the table. */
function Lines({
  columns,
  layoutColumns,
  resizable,
}: {
  columns: ColumnDef<Line>[];
  layoutColumns: LayoutColumns;
  resizable?: boolean;
}): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const layout = useTableLayout(LAYOUT_KEY, layoutColumns);
  const recorded: TableLayoutModel = {
    ...layout,
    setOrder: (next) => {
      ordersSet.push(typeof next === "function" ? next(layout.order) : next);
      layout.setOrder(next);
    },
  };
  const model = useDataTable<Line>({
    columns,
    getRowId: (row) => row.id,
    layout,
    names: DEPLOY_NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: () => {},
    onGroupingChange: () => {},
    onPaginationChange: () => {},
    onSortingChange: setSorting,
    resizable,
    rows: LINES,
    state: {
      columnFilters,
      globalFilter: "",
      grouping: [],
      pagination: { pageIndex: 0, pageSize: 25 },
      sorting,
    },
    viewKey: "lines",
  });
  return (
    <section aria-label="Lines">
      <ColumnsMenu layout={recorded} table={model.table} />
      <DataTable
        empty="No lines."
        filterCounts={NO_COUNTS}
        label="Lines"
        model={model}
        noun={DEPLOY_NOUN}
        onOpenFilterChange={() => {}}
        openFilter={undefined}
        renderGroup={() => null}
        renderRow={({ index, measure, row }) => (
          <tr data-deploy-row={row.id} data-index={index} ref={measure} tabIndex={-1}>
            <DataTableCells row={row} />
          </tr>
        )}
        scrollTestId="lines-scroll"
      />
      <output data-testid="view">
        {JSON.stringify({ columnFilters, sorting, visibility: layout.visibility })}
      </output>
    </section>
  );
}

const unmounts: (() => void)[] = [];
afterEach(() => {
  for (const unmount of unmounts.splice(0)) unmount();
  ordersSet.splice(0);
  localStorage.clear();
});

/** Draws the table as `Lines` does, with nothing saved before it unless the row saved it. */
function draw(props: Parameters<typeof Lines>[0]): void {
  const view = render(<Lines {...props} />);
  unmounts.push(() => view.unmount());
}

/** Takes the table off and forgets what it saved, so the next one starts from nothing. */
function redrawFresh(props: Parameters<typeof Lines>[0]): void {
  for (const unmount of unmounts.splice(0)) unmount();
  localStorage.clear();
  draw(props);
}

/** What the table saved: its layout under `LAYOUT_KEY` (`components/table-storage.ts`). */
function saved(): { order?: string[]; sizing?: Record<string, number> } {
  return JSON.parse(localStorage.getItem(LAYOUT_KEY) ?? "{}");
}

/** The ids of the columns the table draws, in the order it draws them. */
const drawnOrder = () =>
  [...document.querySelectorAll("thead th[data-column]")].map((cell) =>
    cell.getAttribute("data-column")
  );

/** The header cell of column `id`. */
function header(id: string): HTMLElement {
  const cell = document.querySelector<HTMLElement>(`thead th[data-column="${id}"]`);
  if (cell === null) throw new Error(`the table draws no ${id} header`);
  return cell;
}

const panel = () => screen.getByRole("dialog", { name: "Columns" });

async function openMenu(): Promise<void> {
  await userEvent.setup().click(screen.getByRole("button", { name: "Columns" }));
}

/** The panel's entries, one per column it lists, in the order it lists them: each entry's name,
 *  whether it holds the column's tick box, and the names of its items. An entry is a child of the
 *  box the panel draws its content in, its first child (`PanelTrigger`). */
function listing(): { items: string[]; name: string; tick: boolean }[] {
  return [...(panel().firstElementChild?.children ?? [])].map((entry) => ({
    items: [...entry.querySelectorAll("button")].map(
      (button) => button.getAttribute("aria-label") ?? ""
    ),
    name: entry.firstElementChild?.textContent ?? "",
    tick: entry.querySelector('input[type="checkbox"]') !== null,
  }));
}

/** Presses the panel's item `name` as a pointer does in Safari, which focuses no button: with
 *  the focus on the panel's first tick box, `fireEvent.click` moves no focus. The item takes the
 *  focus itself (`focusedPress`), and the panel stays open. */
function press(name: string): HTMLElement {
  const item = within(panel()).getByRole("button", { name });
  act(() => within(panel()).getAllByRole("checkbox")[0]?.focus());
  fireEvent.click(item);
  expect(panel()).toBeInTheDocument();
  expect(document.activeElement).toBe(item);
  return item;
}

/** Drags the header of column `dragged` onto the header of `onto` as a browser does, HTML drag
 *  events alone: `dragstart` on the dragged header's sort button, `dragover` and `drop` on the
 *  header it lands in (as `e2e/table-controls.e2e.ts` dispatches them). */
function dragHeader(dragged: string, onto: string): void {
  const handle = header(dragged).querySelector("button");
  if (handle === null) throw new Error(`the ${dragged} header draws no sort button`);
  fireEvent.dragStart(handle);
  fireEvent.dragOver(header(onto));
  // user-event has no form for the HTML drop used to compare a header drag with a Move press.
  fireEvent.drop(header(onto));
  // user-event has no form for the HTML dragend that finishes the comparison header drag.
  fireEvent.dragEnd(handle);
}

/** Drags the edge of column `id` by `by` px, as a mouse does: a press on the edge, a move over
 *  the document and a release there (as `e2e/table-controls.e2e.ts`'s resize). */
function dragEdge(id: string, by: number): void {
  const edge = header(id).querySelector("span.cursor-col-resize");
  if (edge === null) throw new Error(`the ${id} header draws no edge`);
  fireEvent.mouseDown(edge, { clientX: 500 });
  fireEvent.mouseMove(document, { clientX: 500 + by });
  // user-event has no form for the mouse release that ends the comparison column-resize drag.
  fireEvent.mouseUp(document, { clientX: 500 + by });
}

// INFRA-7684 (plan D3): each column the reader may hide, or whose header drags, or whose edge is
// drawn, has one entry, named as the column is: its tick box where the reader may hide it, the
// Move pair where its header drags (drawn, unpinned, sortable), and the width items where its
// edge is drawn, pinned or not. A header that draws no words is named by its definition.
test("each column lists the items its header and its edge offer, named as the column is", async () => {
  const columns = [
    column("a", "A"),
    column("b", "B", { enableSorting: false }),
    column("h", "H"),
    column("n", "N", { enableHiding: false }),
    column("c", "C"),
    column("color", "", { enableSorting: false, meta: { name: "Colour" } }),
  ];
  draw({
    columns,
    layoutColumns: {
      hiddenByDefault: { h: false },
      ids: ["a", "b", "h", "n", "c", "color"],
      pins: {
        flexible: "a",
        phone: { columns: ["a"], flexibleMin: 0, share: 1, widths: {} },
        wide: { columns: ["a"], share: 1 },
      },
      rowAttribute: "data-deploy-row",
    },
  });
  await openMenu();
  const moves = (name: string) => [`Move ${name} left`, `Move ${name} right`];
  const widths = (name: string) => [
    `Make ${name} narrower`,
    `Make ${name} wider`,
    `${name} default width`,
  ];
  expect(listing()).toEqual([
    { items: widths("A"), name: "A", tick: true },
    { items: widths("B"), name: "B", tick: true },
    { items: [], name: "H", tick: true },
    { items: [...moves("N"), ...widths("N")], name: "N", tick: false },
    { items: [...moves("C"), ...widths("C")], name: "C", tick: true },
    { items: widths("Colour"), name: "Colour", tick: true },
  ]);
  expect(within(panel()).getByRole("checkbox", { name: "Colour" })).toBeChecked();
  expect(header("color").textContent).toBe("");
});

test("a table that does not resize draws no edge, and its menu offers no width item", async () => {
  draw({
    columns: [column("a", "A"), column("b", "B")],
    layoutColumns: { ids: ["a", "b"], rowAttribute: "data-deploy-row" },
    resizable: false,
  });
  await openMenu();
  expect(document.querySelectorAll("span.cursor-col-resize")).toHaveLength(0);
  expect(listing()).toEqual([
    { items: ["Move A left", "Move A right"], name: "A", tick: true },
    { items: ["Move B left", "Move B right"], name: "B", tick: true },
  ]);
});

// A drop on the column before the first a drop reaches writes nothing, and nor does the press:
// the first unpinned column's Move left is held.
test("the first unpinned column's Move left is held, and its press saves no order", async () => {
  draw({
    columns: [column("a", "A"), column("b", "B"), column("c", "C")],
    layoutColumns: { ids: ["a", "b", "c"], rowAttribute: "data-deploy-row" },
  });
  await openMenu();
  const left = press("Move A left");
  expect(left.getAttribute("aria-disabled")).toBe("true");
  expect(ordersSet).toEqual([]);
  expect(saved().order).toEqual([]);
  expect(drawnOrder()).toEqual(["a", "b", "c"]);
});

// Before any order is saved (`layout.order` is `[]`), a move reorders what a drop reorders: the
// table's every leaf column, hidden ones included, and saves the whole of it. Each move's press
// saves the very array a drag of the headers saves for the same move of the drawn columns.
test.each([
  [
    "with no saved order, Move Epic left saves the drop of Epic onto Status",
    {
      drag: ["epic", "status"],
      hidden: ["author"],
      ids: ["key", "status", "epic", "author"],
      item: "Move Epic left",
      order: ["key", "epic", "status", "author"],
    },
  ],
  [
    "Move A right past B, over a hidden H, saves the drop of A onto C",
    {
      drag: ["a", "c"],
      hidden: ["h"],
      ids: ["a", "h", "b", "c"],
      item: "Move A right",
      order: ["h", "b", "a", "c"],
    },
  ],
  [
    "Move A right past B, over two hidden columns, saves the drop of A onto C",
    {
      drag: ["a", "c"],
      hidden: ["h1", "h2"],
      ids: ["a", "h1", "b", "h2", "c"],
      item: "Move A right",
      order: ["h1", "b", "h2", "a", "c"],
    },
  ],
  [
    "Move A right past the last drawn column B saves the drop of B onto A",
    {
      drag: ["b", "a"],
      hidden: ["h"],
      ids: ["a", "h", "b"],
      item: "Move A right",
      order: ["b", "a", "h"],
    },
  ],
  [
    "Move B left saves the drop of B onto A",
    {
      drag: ["b", "a"],
      hidden: ["h"],
      ids: ["a", "h", "b"],
      item: "Move B left",
      order: ["b", "a", "h"],
    },
  ],
] as const)("%s", async (_case, { drag, hidden, ids, item, order }) => {
  const names: Record<string, string> = { author: "Author", epic: "Epic", key: "Key" };
  const props = {
    columns: ids.map((id) => column(id, names[id] ?? id.toUpperCase())),
    layoutColumns: {
      hiddenByDefault: Object.fromEntries(hidden.map((id) => [id, false])),
      ids,
      rowAttribute: "data-deploy-row",
    },
  };
  draw(props);
  expect(saved().order).toEqual([]);
  await openMenu();
  press(item);
  const pressed = saved().order;
  const drawn = drawnOrder();

  redrawFresh(props);
  dragHeader(drag[0], drag[1]);
  expect({ drawn: drawnOrder(), order: saved().order }).toEqual({ drawn, order: pressed });
  expect(pressed).toEqual([...order]);
});

// No drag moves Status past Project, the last drawn column, whose header does not drag: so
// Status's Move right is held, and writes no order.
test("Move right before a last column whose header does not drag is held, and saves no order", async () => {
  draw({
    columns: [column("status", "Status"), column("project", "Project", { enableSorting: false })],
    layoutColumns: { ids: ["status", "project"], rowAttribute: "data-deploy-row" },
  });
  await openMenu();
  const right = press("Move Status right");
  expect(right.getAttribute("aria-disabled")).toBe("true");
  expect(ordersSet).toEqual([]);
  expect(saved().order).toEqual([]);
  expect(drawnOrder()).toEqual(["status", "project"]);
});

// A press of Narrower or Wider saves the width a 24 px drag of the edge saves, from the width the
// column is drawn at and with no clamp to its minimum: from Epic at 124 px with a minimum of 116,
// both save 100 and draw 116, and from there both save 92 and still draw 116. A press is held
// only where it would save the width already saved, where a 24 px drag changes nothing either;
// Default width, the edge's double click, only while no width is saved. No press moves the sort,
// a filter or what is shown, and the panel stays open with the focus on the pressed item.
test("Narrower and Wider save what a 24 px drag of the edge saves, across the column's minimum", async () => {
  const props = {
    columns: [column("epic", "Epic", { minSize: 116, size: 124 }), column("key", "Key")],
    layoutColumns: { ids: ["epic", "key"], rowAttribute: "data-deploy-row" },
  };
  const view = () => screen.getByTestId("view").textContent;
  const width = () => [saved().sizing?.epic, header("epic").style.width];

  draw(props);
  await openMenu();
  const before = view();
  const reset = within(panel()).getByRole("button", { name: "Epic default width" });
  expect(reset.getAttribute("aria-disabled")).toBe("true");
  press("Make Epic wider");
  const pressedWider = width();
  press("Epic default width");
  expect(width()).toEqual([undefined, "124px"]);
  expect(within(panel()).getByRole("button", { name: "Epic default width" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  press("Make Epic narrower");
  const pressedOnce = width();
  press("Make Epic narrower");
  const pressedTwice = width();
  const narrower = within(panel()).getByRole("button", { name: "Make Epic narrower" });
  expect(narrower.getAttribute("aria-disabled")).toBe("true");
  press("Make Epic narrower");
  expect(width()).toEqual(pressedTwice);
  expect(view()).toBe(before);

  redrawFresh(props);
  dragEdge("epic", 24);
  const draggedWider = width();
  redrawFresh(props);
  dragEdge("epic", -24);
  const draggedOnce = width();
  dragEdge("epic", -24);
  const draggedTwice = width();

  expect({ pressedOnce, pressedTwice, pressedWider }).toEqual({
    pressedOnce: draggedOnce,
    pressedTwice: draggedTwice,
    pressedWider: draggedWider,
  });
  expect({ pressedOnce, pressedTwice, pressedWider }).toEqual({
    pressedOnce: [100, "116px"],
    pressedTwice: [92, "116px"],
    pressedWider: [148, "148px"],
  });
});
