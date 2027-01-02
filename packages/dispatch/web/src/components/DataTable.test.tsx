import { afterEach, expect, spyOn, test } from "bun:test";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { jump, onFakeClock } from "../__tests__/fake-clock";
import { openList, optionNames, rows as optionsOf, pickNamed } from "../__tests__/list-picks";
import { watchScrolls } from "../__tests__/scroll-box";
import { userOnFakeClock } from "../__tests__/user";
import { useKeymapScope } from "../hooks/keymap";
import { selectedCardBg, surfaceMutedHoverBg } from "../theme/classes";
import type { ControlSize } from "./control-names";
import {
  type ColumnFilterRenderer,
  DataTable,
  type DataTableNames,
  type DataTableProps,
  DataTableRow,
  type RowNoun,
  useDataTable,
} from "./DataTable";
import { KeymapProvider } from "./KeymapProvider";
import { HAND_OFF_CONTAINER_ATTRIBUTE, ListGroupRow } from "./list/ListFrame";
import type { PagerOptions } from "./Pager";
import { type LayoutColumns, useTableLayout } from "./table-layout";

interface Deploy {
  id: string;
  service: string;
  state: string;
  minutes: number;
  region: string;
}

const COLUMNS: ColumnDef<Deploy>[] = [
  { accessorFn: (row) => row.id, enableColumnFilter: false, header: "Deploy", id: "deploy" },
  {
    accessorFn: (row) => row.service,
    filterFn: "includesString",
    header: "Service",
    id: "service",
    meta: { text: true },
  },
  { accessorFn: (row) => row.state, enableColumnFilter: false, header: "State", id: "state" },
  {
    accessorFn: (row) => row.minutes,
    enableColumnFilter: false,
    header: "Minutes",
    id: "minutes",
    sortDescFirst: false,
  },
  { accessorFn: (row) => row.region, enableColumnFilter: false, header: "Region", id: "region" },
];
const PICKED_COLUMNS: ColumnDef<Deploy>[] = COLUMNS.map((column) =>
  column.id === "region" || column.id === "state"
    ? { ...column, enableColumnFilter: true, filterFn: "arrIncludesSome" }
    : column
);
const PICKED_COUNTS: Readonly<Record<string, ReadonlyMap<string, number>>> = {
  region: new Map([
    ["eu", 2],
    ["us", 1],
  ]),
  state: new Map([
    ["live", 2],
    ["rolled back", 1],
  ]),
};
const LAYOUT_COLUMNS: LayoutColumns = {
  ids: COLUMNS.flatMap((column) => (column.id === undefined ? [] : [column.id])),
  rowAttribute: "data-deploy-row",
};

const DEPLOY_PAGER: PagerOptions = {
  pageSizes: [10, 25, 50],
  testId: "deploys-pager",
};

const PINNED_LAYOUT: LayoutColumns = {
  ids: LAYOUT_COLUMNS.ids,
  minimums: { deploy: 80, service: 120 },
  pins: {
    flexible: "service",
    phone: {
      columns: ["deploy", "service"],
      flexibleMin: 110,
      share: 0.8,
      widths: { deploy: 100 },
    },
    wide: { columns: ["deploy", "service"], share: 0.6 },
  },
  rowAttribute: "data-deploy-row",
  sizes: { deploy: 120, minutes: 100, region: 100, service: 240, state: 100 },
};

const DEPLOYS: Deploy[] = [
  { id: "d1", minutes: 9, region: "eu", service: "billing", state: "live" },
  { id: "d2", minutes: 2, region: "us", service: "search", state: "live" },
  { id: "d3", minutes: 5, region: "eu", service: "ledger", state: "rolled back" },
];

const NO_COUNTS: ReadonlyMap<string, number> = new Map();

function Deploys({
  columns = COLUMNS,
  counts,
  everyRow,
  fillColumn,
  filterCounted,
  focusTarget,
  groupSlot,
  grouping: initialGrouping = [],
  groupOrder,
  highlighted,
  layoutColumns = LAYOUT_COLUMNS,
  layoutKey = "deploys",
  names = DEPLOY_NAMES,
  noun = DEPLOY_NOUN,
  pageIndex = 0,
  pageSize = 25,
  pager = DEPLOY_PAGER,
  renderFilter,
  rowHeight,
  rows = DEPLOYS,
  serverPage,
  size,
  stackColumns,
  trailingWidth,
}: {
  columns?: ColumnDef<Deploy>[];
  counts?: Readonly<Record<string, ReadonlyMap<string, number>>>;
  everyRow?: boolean;
  fillColumn?: string;
  filterCounted?: DataTableProps<Deploy>["filterCounted"];
  focusTarget?: string;
  groupSlot?: ReactNode;
  grouping?: GroupingState;
  groupOrder?: (columnId: string, a: string, b: string) => number;
  highlighted?: string;
  layoutColumns?: LayoutColumns;
  layoutKey?: string;
  names?: DataTableNames;
  noun?: RowNoun;
  pageIndex?: number;
  pageSize?: number;
  pager?: PagerOptions | null;
  renderFilter?: ColumnFilterRenderer<Deploy>;
  rowHeight?: number;
  rows?: Deploy[];
  serverPage?: { readonly rowCount: number };
  size?: ControlSize;
  stackColumns?: readonly string[];
  trailingWidth?: number;
}): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>(initialGrouping);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex, pageSize });
  const [openFilter, setOpenFilter] = useState<string>();
  const [rolledBack, setRolledBack] = useState<ReadonlySet<string>>(new Set());
  const layout = useTableLayout(layoutKey, layoutColumns);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  const model = useDataTable<Deploy>({
    columns,
    everyRow,
    getRowId: (row) => row.id,
    ...(groupOrder === undefined
      ? {}
      : {
          groupOrder: {
            compare: groupOrder,
            heading: (columnId: string, row: Deploy) => (columnId === "region" ? row.region : ""),
          },
        }),
    layout,
    names,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rowHeight,
    rows,
    serverPage,
    state,
    viewKey: JSON.stringify(state),
  });
  return (
    <section aria-label={layoutKey}>
      {focusTarget === undefined ? null : (
        <button type="button" onClick={() => model.focusRow(focusTarget, "button", "nearest")}>
          Return to row
        </button>
      )}
      <DataTable
        empty="No deploys match."
        fillColumn={fillColumn}
        filterCounted={filterCounted}
        filterCounts={counts?.[openFilter ?? ""] ?? NO_COUNTS}
        label={`Deploys ${layoutKey}`}
        model={model}
        noun={noun}
        onOpenFilterChange={setOpenFilter}
        openFilter={openFilter}
        pager={pager ?? undefined}
        renderFilter={renderFilter}
        scrollTestId={`${layoutKey}-scroll`}
        size={size}
        stackColumns={stackColumns}
        trailingWidth={trailingWidth}
      >
        {({ group, index, measure, row }) =>
          row === undefined ? (
            <ListGroupRow
              columns={model.table.getVisibleLeafColumns().length}
              continued={false}
              expanded={group.row.getIsExpanded()}
              form="table"
              index={index}
              label={`${group.row.getIsExpanded() ? "Collapse" : "Expand"} ${String(group.row.groupingValue)}`}
              measure={measure}
              onToggle={group.row.getToggleExpandedHandler()}
              title={String(group.row.groupingValue)}
              width={300}
            >
              {groupSlot ?? <span>{group.row.getLeafRows().length} deploys</span>}
            </ListGroupRow>
          ) : (
            <DataTableRow
              chosen={row.id === highlighted}
              data-deploy-row={row.id}
              index={index}
              measure={measure}
              row={row}
            >
              {trailingWidth === undefined ? undefined : rolledBack.has(row.id) ? null : (
                <button
                  onClick={() => setRolledBack((done) => new Set(done).add(row.id))}
                  type="button"
                >
                  Roll back {row.id}
                </button>
              )}
            </DataTableRow>
          )
        }
      </DataTable>
    </section>
  );
}

function Scope(): ReactNode {
  useKeymapScope("agents");
  return null;
}

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  localStorage.clear();
});

function draw(tree: ReactNode, boxWidth?: number) {
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid?.endsWith("-scroll") ? 600 : (descriptor?.get?.call(this) ?? 0);
    },
  });
  if (boxWidth !== undefined) {
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      const box = this.getAttribute("data-testid")?.endsWith("-scroll") === true;
      return new DOMRect(0, 0, box ? boxWidth : 100, 40);
    });
    restores.push(() => rect.mockRestore());
  }
  const view = render(tree);
  restores.push(() => {
    view.unmount();
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "clientHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  });
  return view;
}

const listed = (table: HTMLElement) =>
  [...table.querySelectorAll("[data-deploy-row]")].map((row) =>
    row.getAttribute("data-deploy-row")
  );

test("draws the rows it is given, of a type that is not an issue, under its label", async () => {
  draw(<Deploys />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(listed(table)).toEqual(["d1", "d2", "d3"]);
  expect(within(table).getByText("billing")).toBeInTheDocument();
  expect(screen.getByText("3 of 3 deploys")).toBeInTheDocument();
});

test("sorts by a column's value when its header is pressed", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  await user.click(within(table).getByRole("button", { name: "Minutes" }));

  expect(listed(table)).toEqual(["d2", "d3", "d1"]);
  expect(within(table).getByRole("columnheader", { name: /Minutes/ })).toHaveAttribute(
    "aria-sort",
    "ascending"
  );
});

test("a press with Shift on a second header sorts the rows that the first leaves equal", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  await user.click(within(table).getByRole("button", { name: "State" }));
  expect(listed(table)).toEqual(["d1", "d2", "d3"]);
  await user.keyboard("{Shift>}");
  await user.click(within(table).getByRole("button", { name: "Minutes" }));
  await user.keyboard("{/Shift}");

  expect(listed(table)).toEqual(["d2", "d1", "d3"]);
  for (const name of [/State/, /Minutes/]) {
    expect(within(table).getByRole("columnheader", { name })).toHaveAttribute(
      "aria-sort",
      "ascending"
    );
  }
});

test("hovering a sortable header's name shows its name and the sort and drag hint", async () => {
  draw(<Deploys />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const name = within(table).getByText("Minutes");
  expect(name.closest("[title]")).toHaveAttribute(
    "title",
    "Sort by Minutes (shift-click to add a second sort); drag to move the column"
  );
});

test("filters by the text typed into a column's filter", async () => {
  const user = userEvent.setup();
  draw(<Deploys />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  await user.click(within(table).getByRole("button", { name: "Filter Service" }));
  await user.type(screen.getByRole("textbox", { name: "Filter Service" }), "led");

  expect(listed(table)).toEqual(["d3"]);
  expect(screen.getByText("1 of 3 deploys")).toBeInTheDocument();
});

test("the shared filter draws a count beside each value its caller says is counted, in that column alone", async () => {
  const user = userEvent.setup();
  draw(
    <Deploys
      columns={PICKED_COLUMNS}
      counts={PICKED_COUNTS}
      filterCounted={(column, value) => column !== "region" || value === "eu"}
    />
  );

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const options = async (header: string) => {
    await user.click(within(table).getByRole("button", { name: `Filter ${header}` }));
    const names = optionNames(screen.getByRole("listbox", { name: `${header} options` }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    return names;
  };
  expect(await options("Region")).toEqual(["eu, 2 deploys", "us"]);
  expect(await options("State")).toEqual(["live, 2 deploys", "rolled back, 1 deploy"]);
});

test("pages its rows and moves to the next page", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 12 }, (_, index) => ({
    id: `d${index + 1}`,
    minutes: index,
    region: "eu",
    service: `service ${index + 1}`,
    state: "live",
  }));
  draw(<Deploys pageSize={10} rows={rows} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(listed(table)).toHaveLength(10);
  expect(screen.getByText("Rows 1–10 of 12")).toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "Next ›" }));

  expect(listed(table)).toEqual(["d11", "d12"]);
  expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
});

test("a pager step that reaches the last page or the first keeps the focus, refused rather than disabled", async () => {
  const user = userEvent.setup();
  const rows = Array.from({ length: 12 }, (_, index) => ({
    id: `d${index + 1}`,
    minutes: index,
    region: "eu",
    service: `service ${index + 1}`,
    state: "live",
  }));
  draw(<Deploys pageSize={10} rows={rows} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const previous = screen.getByRole<HTMLButtonElement>("button", { name: "‹ Previous" });
  const next = screen.getByRole<HTMLButtonElement>("button", { name: "Next ›" });
  expect(previous).toHaveAttribute("aria-disabled", "true");
  expect(previous.disabled).toBe(false);
  expect(next).not.toHaveAttribute("aria-disabled");

  act(() => next.focus());
  await user.keyboard("{Enter}");
  expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
  expect(next).toHaveAttribute("aria-disabled", "true");
  expect(next.disabled).toBe(false);
  expect(next).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(listed(table)).toEqual(["d11", "d12"]);
  expect(next).toHaveFocus();

  act(() => previous.focus());
  await user.keyboard("{Enter}");
  expect(screen.getByText("Page 1 of 2")).toBeInTheDocument();
  expect(previous).toHaveAttribute("aria-disabled", "true");
  expect(previous.disabled).toBe(false);
  expect(previous).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(listed(table)).toHaveLength(10);
  expect(previous).toHaveFocus();
});

test("groups its rows with the headings in the caller's order", async () => {
  draw(<Deploys groupOrder={(_column, a, b) => b.localeCompare(a)} grouping={["region"]} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(
    within(table)
      .getAllByRole("button", { name: /^(Collapse|Expand) / })
      .map((toggle) => toggle.getAttribute("aria-label"))
  ).toEqual(["Collapse us", "Collapse eu"]);
  expect(listed(table)).toEqual(["d2", "d1", "d3"]);
});

test("a group's heading row folds its rows away and opens them again, with the caller's slot beside it", async () => {
  const user = userEvent.setup();
  draw(<Deploys groupOrder={(_column, a, b) => a.localeCompare(b)} grouping={["region"]} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const eu = within(table).getByRole("button", { name: "Collapse eu" });
  expect(eu).toHaveAttribute("aria-expanded", "true");
  expect(eu).toHaveTextContent(/^eu$/);
  expect(eu.querySelector("svg")).toHaveClass("rotate-90");
  expect(eu.closest("td")).toHaveAttribute("colspan", "5");
  expect(within(table).getByText("2 deploys")).toBeInTheDocument();
  await user.click(eu);
  expect(listed(table)).toEqual(["d2"]);
  const folded = within(table).getByRole("button", { name: "Expand eu" });
  expect(folded).toHaveAttribute("aria-expanded", "false");
  expect(folded).toHaveTextContent(/^eu$/);
  expect(folded.querySelector("svg")).not.toHaveClass("rotate-90");
  await user.click(folded);
  expect(listed(table)).toEqual(["d1", "d3", "d2"]);
});

test("says the caller's own words when no row is listed", async () => {
  draw(<Deploys rows={[]} />);

  await screen.findByRole("table", { name: "Deploys deploys" });
  expect(screen.getByText("No deploys match.")).toBeInTheDocument();
});

test("keeps its own columns' widths, order and visibility under the whole key it is given", async () => {
  const stored = {
    order: ["region", "deploy"],
    sizing: { minutes: 210 },
    visibility: { state: false },
  };
  localStorage.setItem("deploys", JSON.stringify(stored));
  draw(
    <>
      <Deploys layoutKey="deploys" />
      <Deploys layoutKey="releases" />
    </>
  );

  const deploys = await screen.findByRole("table", { name: "Deploys deploys" });
  const releases = screen.getByRole("table", { name: "Deploys releases" });
  const headings = (table: HTMLElement) =>
    within(table)
      .getAllByRole("columnheader")
      .map((header) => header.querySelector("button")?.textContent);
  expect(headings(deploys)).toEqual(["Region", "Deploy", "Service", "Minutes"]);
  expect(within(deploys).getByRole("columnheader", { name: /Minutes/ })).toHaveStyle({
    width: "210px",
  });
  expect(headings(releases)).toEqual(["Deploy", "Service", "State", "Minutes", "Region"]);
  expect(JSON.parse(localStorage.getItem("deploys") ?? "{}")).toEqual(stored);
  expect(JSON.parse(localStorage.getItem("releases") ?? "{}")).toEqual({
    order: [],
    sizing: {},
    visibility: {},
  });
});

test("a table that changes its layout key draws the layout of the new key and keeps the one it leaves", async () => {
  const open = { order: [], sizing: { minutes: 210 }, visibility: { state: false } };
  const done = { order: ["region", "deploy"], sizing: {}, visibility: { minutes: false } };
  localStorage.setItem("open", JSON.stringify(open));
  localStorage.setItem("done", JSON.stringify(done));
  const view = draw(<Deploys layoutKey="open" />);
  const headings = (name: string) =>
    within(screen.getByRole("table", { name }))
      .getAllByRole("columnheader")
      .map((header) => header.dataset.column);
  expect(headings("Deploys open")).toEqual(["deploy", "service", "minutes", "region"]);

  view.rerender(<Deploys layoutKey="done" />);

  expect(headings("Deploys done")).toEqual(["region", "deploy", "service", "state"]);
  expect(JSON.parse(localStorage.getItem("open") ?? "{}")).toEqual(open);
  expect(JSON.parse(localStorage.getItem("done") ?? "{}")).toEqual(done);

  view.rerender(<Deploys layoutKey="open" />);

  expect(headings("Deploys open")).toEqual(["deploy", "service", "minutes", "region"]);
  expect(JSON.parse(localStorage.getItem("done") ?? "{}")).toEqual(done);
});

test("on a phone the columns the caller names come first, whatever order the reader gave the others", async () => {
  const layoutColumns: LayoutColumns = { ...PINNED_LAYOUT, phoneLead: ["minutes"] };
  localStorage.setItem("led", JSON.stringify({ order: ["region", "deploy"] }));
  const order = () => screen.getAllByRole("columnheader").map((header) => header.dataset.column);

  draw(<Deploys layoutColumns={layoutColumns} layoutKey="led" />, 1400);
  expect(order()).toEqual(["deploy", "service", "region", "state", "minutes"]);

  for (const restore of restores.splice(0)) restore();
  draw(<Deploys layoutColumns={layoutColumns} layoutKey="led" />, 390);
  expect(order()).toEqual(["deploy", "service", "minutes", "region", "state"]);
});

test("a table whose server pages draws every row of the page it is given and counts its pages from the server's rows", async () => {
  draw(
    <Deploys
      pageIndex={1}
      pageSize={10}
      pager={{ ...DEPLOY_PAGER, total: false }}
      serverPage={{ rowCount: 23 }}
    />
  );

  expect(listed(await screen.findByRole("table", { name: "Deploys deploys" }))).toEqual([
    "d1",
    "d2",
    "d3",
  ]);
  expect(screen.getByText("Page 2 of 3")).toBeInTheDocument();
  expect(screen.getByText("Rows 11–20")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Next ›" })).not.toHaveAttribute("aria-disabled");
});

test("a view change scrolls the box to its top and a data change keeps it where it was", async () => {
  const user = userEvent.setup();
  const rows = (service: string) =>
    Array.from({ length: 20 }, (_, index) => ({
      id: `d${index + 1}`,
      minutes: index,
      region: "eu",
      service: `${service} ${index + 1}`,
      state: "live",
    }));
  const view = draw(<Deploys rows={rows("billing")} />);
  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const box = screen.getByTestId("deploys-scroll");

  box.scrollTop = 200;
  view.rerender(<Deploys rows={rows("ledger")} />);
  await screen.findByText("ledger 1");
  expect(box.scrollTop).toBe(200);

  await user.click(within(table).getByRole("button", { name: "Minutes" }));
  expect(box.scrollTop).toBe(0);
});

test("a table given no pager draws none", async () => {
  draw(<Deploys pager={null} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(listed(table)).toEqual(["d1", "d2", "d3"]);
  expect(screen.queryByTestId("deploys-pager")).toBeNull();
  expect(screen.queryByRole("button", { name: pickNamed("Rows per page") })).toBeNull();
  expect(screen.queryByRole("button", { name: "Next ›" })).toBeNull();
});

test("walks the rows by the attribute and the keymap scope the caller gives", async () => {
  const user = userEvent.setup();
  draw(
    <KeymapProvider>
      <Scope />
      <Deploys />
    </KeymapProvider>
  );

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(table.querySelector("[data-issue-row]")).toBeNull();
  const rows = [...table.querySelectorAll<HTMLElement>("[data-deploy-row]")];

  await user.keyboard("j");
  expect(rows[0]).toHaveFocus();
  await user.keyboard("j");
  expect(rows[1]).toHaveFocus();
  await user.keyboard("k");
  expect(rows[0]).toHaveFocus();
});

test("the row keys pass over a group's heading line between two rows, both ways", async () => {
  const user = userEvent.setup();
  draw(
    <KeymapProvider>
      <Scope />
      <Deploys groupOrder={(_column, a, b) => a.localeCompare(b)} grouping={["region"]} />
    </KeymapProvider>
  );

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const heading = within(table).getByRole("button", { name: "Collapse us" }).closest("tr");
  expect(heading?.hasAttribute(HAND_OFF_CONTAINER_ATTRIBUTE)).toBe(true);
  expect(heading?.hasAttribute("data-deploy-row")).toBe(false);
  expect(listed(table)).toEqual(["d1", "d3", "d2"]);
  const focusedRow = () => document.activeElement?.getAttribute("data-deploy-row") ?? null;

  await user.keyboard("j");
  expect(focusedRow()).toBe("d1");
  await user.keyboard("j");
  expect(focusedRow()).toBe("d3");
  await user.keyboard("j");
  expect(focusedRow()).toBe("d2");
  await user.keyboard("k");
  expect(focusedRow()).toBe("d3");
  await user.keyboard("k");
  expect(focusedRow()).toBe("d1");
});

const BESIDE_NAMES: DataTableNames = {
  ...DEPLOY_NAMES,
  keymap: { ...DEPLOY_NAMES.keymap, moveFrom: "row" },
};

for (const order of [
  ["main", "beside"],
  ["beside", "main"],
]) {
  test(`each of two tables on a page answers its keys from its own rows, and the main one from outside every table (${order.join(" before ")})`, async () => {
    const user = userEvent.setup();
    draw(
      <KeymapProvider>
        <Scope />
        {order.map((key) => (
          <Deploys key={key} layoutKey={key} names={key === "main" ? DEPLOY_NAMES : BESIDE_NAMES} />
        ))}
      </KeymapProvider>
    );
    await screen.findByRole("table", { name: "Deploys beside" });
    const [main, beside] = ["main", "beside"].map((key) => [
      ...screen
        .getByRole("table", { name: `Deploys ${key}` })
        .querySelectorAll<HTMLElement>("[data-deploy-row]"),
    ]);

    await user.keyboard("j");
    expect(main?.[0], "j from the page").toHaveFocus();
    act(() => beside?.[0]?.focus());
    await user.keyboard("j");
    expect(beside?.[1], "j from the table beside").toHaveFocus();
    await user.keyboard("k");
    expect(beside?.[0], "k from the table beside").toHaveFocus();
    act(() => main?.[1]?.focus());
    await user.keyboard("j");
    expect(main?.[2], "j from the main table").toHaveFocus();
    const sort = within(screen.getByRole("table", { name: "Deploys beside" })).getByRole("button", {
      name: "Minutes",
    });
    act(() => sort.focus());
    await user.keyboard("j");
    expect(sort, "j from the header of the table beside").toHaveFocus();
  });
}

test("a header cell draws the filter its caller gives it, not one of its own", async () => {
  const user = userEvent.setup();
  draw(
    <Deploys
      renderFilter={({ column }) => (
        <button onClick={() => column.setFilterValue("led")} type="button">
          Facets for {String(column.columnDef.header)}
        </button>
      )}
    />
  );

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(screen.queryByRole("button", { name: "Filter Service" })).toBeNull();

  await user.click(within(table).getByRole("button", { name: "Facets for Service" }));

  expect(listed(table)).toEqual(["d3"]);
});

// If this test fails because it is brittle, delete it.
test("a column the caller names stacks its controls in a box under 640 px", async () => {
  draw(<Deploys stackColumns={["service"]} />, 390);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const controls = (name: RegExp) =>
    within(table).getByRole("columnheader", { name }).querySelector("span")?.className ?? "";
  expect(controls(/Service/)).toContain("flex-col");
  expect(controls(/Minutes/)).not.toContain("flex-col");
});

test("the column the caller names takes what the box has over the other columns' widths", async () => {
  const widths = (table: HTMLElement) =>
    within(table)
      .getAllByRole("columnheader")
      .map((header) => header.style.width);
  draw(<Deploys fillColumn="service" />, 1400);

  const filled = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(filled.style.minWidth).toBe("100%");
  expect(widths(filled)).toEqual(["150px", "", "150px", "150px", "150px"]);

  for (const restore of restores.splice(0)) restore();
  draw(<Deploys fillColumn="service" layoutColumns={PINNED_LAYOUT} layoutKey="pinned" />, 1400);
  const pinned = await screen.findByRole("table", { name: "Deploys pinned" });
  expect(pinned.style.minWidth).toBe("");
  expect(widths(pinned).slice(0, 2)).toEqual(["120px", "240px"]);

  for (const restore of restores.splice(0)) restore();
  draw(<Deploys />, 1400);
  const plain = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(plain.style.minWidth).toBe("");
  expect(widths(plain)).toEqual(["150px", "150px", "150px", "150px", "150px"]);
});

test("a trailing action cell is drawn after the columns, under a head cell of its width", async () => {
  draw(<Deploys trailingWidth={104} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const headers = within(table).getAllByRole("columnheader");
  expect(headers).toHaveLength(COLUMNS.length + 1);
  expect(headers.at(-1)?.textContent).toBe("");
  expect(headers.at(-1)?.style.width).toBe("104px");

  const row = table.querySelector<HTMLElement>('[data-deploy-row="d2"]');
  expect(row?.querySelectorAll("td")).toHaveLength(COLUMNS.length + 1);
  expect(
    within(row as HTMLElement).getByRole("button", { name: "Roll back d2" })
  ).toBeInTheDocument();
});

test("a row's control that takes itself away hands the focus to the row", async () => {
  const user = userEvent.setup();
  draw(<Deploys trailingWidth={104} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const row = table.querySelector<HTMLElement>('[data-deploy-row="d2"]');
  if (row === null) throw new Error("no row d2 is drawn");
  act(() => within(row).getByRole("button", { name: "Roll back d2" }).focus());
  await user.keyboard("{Enter}");
  expect(within(row).queryByRole("button", { name: "Roll back d2" })).toBeNull();
  expect(row).toHaveFocus();
});

test("a painted row is painted to its left edge, pinned cells included", async () => {
  draw(<Deploys highlighted="d2" layoutColumns={PINNED_LAYOUT} />, 1400);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const cells = (id: string) => [
    ...(table.querySelector(`[data-deploy-row="${id}"]`)?.querySelectorAll("td") ?? []),
  ];
  const painted = cells("d2");
  expect(painted[0]?.parentElement).toHaveClass(selectedCardBg);
  expect(painted[0]).toHaveClass("sticky", "bg-inherit");
  expect(painted[1]).toHaveClass("sticky", "bg-inherit");
  expect(painted[2]).not.toHaveClass("bg-inherit");
  const resting = cells("d1");
  expect(resting[0]?.parentElement).toHaveClass(
    surfaceMutedHoverBg,
    "hover:*:data-pinned:bg-inherit"
  );
  expect(resting[0]).toHaveClass("sticky", "bg-surface");
  expect(resting[0]).toHaveAttribute("data-pinned");
  expect(resting[2]).not.toHaveAttribute("data-pinned");
});

test("a group's heading names the caller's title, with the caller's slot beside it", async () => {
  const user = userEvent.setup();
  draw(
    <Deploys
      groupOrder={(_column, a, b) => a.localeCompare(b)}
      groupSlot={<button type="button">Roll back the group</button>}
      grouping={["region"]}
    />
  );

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const toggle = within(table).getByRole("button", { name: "Collapse eu" });
  expect(toggle).toHaveTextContent("eu");
  const slot = within(table).getAllByRole("button", { name: "Roll back the group" })[0];
  expect(toggle.contains(slot as Node)).toBe(false);
  expect(listed(table)).toEqual(["d1", "d3", "d2"]);

  await user.click(toggle);
  expect(listed(table)).toEqual(["d2"]);
});

test("a group's heading toggle is the shared disclosure, with its triangle before the title", async () => {
  draw(<Deploys groupOrder={(_column, a, b) => a.localeCompare(b)} grouping={["region"]} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const toggle = within(table).getByRole("button", { name: "Collapse eu" });
  expect(toggle).toHaveAttribute("data-design-focus", "");
  expect(toggle).toHaveAttribute("data-list-group-toggle", "");
  expect(toggle.className).not.toContain("bar-control");
  expect(toggle.firstElementChild?.tagName.toLowerCase()).toBe("svg");
  expect(toggle.firstElementChild?.classList.contains("rotate-90")).toBe(true);
  expect(toggle.textContent).toBe("eu");
});

test("the pager counts in the caller's nouns and offers the caller's page sizes", async () => {
  const user = userEvent.setup();
  draw(
    <Deploys
      noun={{
        group: { one: "region", many: "regions" },
        line: { one: "line", many: "lines" },
        many: "deploys",
        one: "deploy",
      }}
      pager={{ pageSizes: [5, 20], testId: "deploys-pager" }}
    />
  );

  await screen.findByRole("table", { name: "Deploys deploys" });
  const pager = screen.getByTestId("deploys-pager");
  expect(within(pager).getByText("3 of 3 deploys")).toBeInTheDocument();
  expect(within(pager).getByText("Lines 1–3 of 3")).toBeInTheDocument();
  expect(optionsOf(await openList(user, "Lines per page"))).toEqual(["5 per page", "20 per page"]);
});

interface Priority {
  id: string;
  name: string;
  owner: string;
  inFlight: number;
  waiting: number;
}

const PRIORITY_COLUMNS: ColumnDef<Priority>[] = [
  { accessorFn: (row) => row.name, enableColumnFilter: false, header: "Priority", id: "priority" },
  { accessorFn: (row) => row.owner, enableColumnFilter: false, header: "Owner", id: "owner" },
  {
    accessorFn: (row) => row.inFlight,
    enableColumnFilter: false,
    header: "In flight",
    id: "inFlight",
  },
  {
    accessorFn: (row) => row.waiting,
    enableColumnFilter: false,
    header: "Waiting",
    id: "waiting",
  },
];

const PRIORITY_LAYOUT: LayoutColumns = {
  hiddenByDefault: { waiting: false },
  ids: ["priority", "owner", "inFlight", "waiting"],
  minimums: { priority: 200 },
  rowAttribute: "data-priority-row",
  sizes: { inFlight: 90, owner: 160, priority: 140, waiting: 90 },
};

const PRIORITY_NAMES: DataTableNames = {
  groupAttribute: "data-priority-group",
  keymap: {
    next: { id: "priorities-next", keys: "j", label: "Next priority" },
    open: { id: "priorities-open", keys: "o", label: "Open priority" },
    openOnEnter: { id: "priorities-open-enter", keys: "Enter", label: "Open the focused priority" },
    previous: { id: "priorities-previous", keys: "k", label: "Previous priority" },
    scope: "agents",
    select: { id: "priorities-select", keys: "x", label: "Select or deselect the priority" },
  },
  linkAttribute: "data-priority-link",
  rowAttribute: "data-priority-row",
};

const PRIORITIES: Priority[] = [
  { id: "p1", inFlight: 4, name: "Nothing waits on a person", owner: "sami", waiting: 2 },
  { id: "p2", inFlight: 1, name: "One table in Dispatch", owner: "ash", waiting: 0 },
];

function Priorities({ layoutKey = "priorities" }: { layoutKey?: string }): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: 25 });
  const layout = useTableLayout(layoutKey, PRIORITY_LAYOUT);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  const model = useDataTable<Priority>({
    columns: PRIORITY_COLUMNS,
    getRowId: (row) => row.id,
    layout,
    names: PRIORITY_NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: PRIORITIES,
    state,
    viewKey: JSON.stringify(state),
  });
  return (
    <section aria-label={layoutKey}>
      <p>{model.table.getSelectedRowModel().rows.length} picked</p>
      <button onClick={() => model.table.getRowModel().rows[0]?.toggleSelected(true)} type="button">
        Pick the first priority
      </button>
      <DataTable
        empty="No priority matches."
        filterCounts={NO_COUNTS}
        label={`Priorities ${layoutKey}`}
        model={model}
        noun={{
          group: { one: "group", many: "groups" },
          line: { one: "row", many: "rows" },
          many: "priorities",
          one: "priority",
        }}
        onOpenFilterChange={() => undefined}
        openFilter={undefined}
        scrollTestId={`${layoutKey}-scroll`}
      >
        {({ row, index, measure }) =>
          row === undefined ? null : (
            <DataTableRow data-priority-row={row.id} index={index} measure={measure} row={row} />
          )
        }
      </DataTable>
    </section>
  );
}

test("the layout is the one object the caller gives, pins and all", async () => {
  draw(<Priorities />, 1400);

  const table = await screen.findByRole("table", { name: "Priorities priorities" });
  const headers = within(table).getAllByRole("columnheader");
  expect(headers.map((header) => header.querySelector("button")?.textContent)).toEqual([
    "Priority",
    "Owner",
    "In flight",
  ]);
  expect(headers.map((header) => header.style.width)).toEqual(["200px", "160px", "90px"]);
  expect(headers.map((header) => header.style.left)).toEqual(["", "", ""]);
});

test("the pins the caller names are held on a wide screen and on a phone", async () => {
  draw(<Deploys layoutColumns={PINNED_LAYOUT} layoutKey="pinned" />, 1400);

  const wide = within(await screen.findByRole("table", { name: "Deploys pinned" })).getAllByRole(
    "columnheader"
  );
  expect(wide.slice(0, 3).map((header) => [header.style.width, header.style.left])).toEqual([
    ["120px", "0px"],
    ["240px", "120px"],
    ["100px", ""],
  ]);

  for (const restore of restores.splice(0)) restore();
  draw(<Deploys layoutColumns={PINNED_LAYOUT} layoutKey="pinned" />, 390);

  const phone = within(await screen.findByRole("table", { name: "Deploys pinned" })).getAllByRole(
    "columnheader"
  );
  expect(phone.slice(0, 3).map((header) => [header.style.width, header.style.left])).toEqual([
    ["100px", "0px"],
    ["212px", "100px"],
    ["100px", ""],
  ]);
});

const LINE_PX = 40;

function linesTall(boxHeight?: number): void {
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      if (boxHeight !== undefined && this.dataset.testid?.endsWith("-scroll")) return boxHeight;
      return this.dataset.index === undefined ? (descriptor?.get?.call(this) ?? 0) : LINE_PX;
    },
  });
  restores.push(() => {
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "offsetHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  });
}

function manyDeploys(count: number): Deploy[] {
  return Array.from({ length: count }, (_, index) => ({
    id: `d${index + 1}`,
    minutes: index,
    region: index % 2 === 0 ? "eu" : "us",
    service: `service ${index + 1}`,
    state: "live",
  }));
}

function scrollBoxTo(box: HTMLElement, top: number): void {
  act(() => {
    box.scrollTop = top;
    box.dispatchEvent(new Event("scroll"));
  });
}

const places = (table: HTMLElement) =>
  [...table.querySelectorAll("tbody tr[data-index]")].map((line) =>
    line.getAttribute("aria-rowindex")
  );

test("the table counts every row of its page for a screen reader, drawn or not, and each drawn line says its place", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    linesTall();
    draw(
      <>
        <Deploys layoutKey="flat" pageSize={100} pager={null} rows={manyDeploys(60)} />
        <Deploys
          groupOrder={(_column, a, b) => a.localeCompare(b)}
          grouping={["region"]}
          layoutKey="grouped"
          pageSize={10}
          rows={manyDeploys(12)}
        />
      </>
    );

    const flat = await screen.findByRole("table", { name: "Deploys flat" });
    expect(flat).toHaveAttribute("aria-rowcount", "61");
    expect(flat.querySelector("thead tr")).toHaveAttribute("aria-rowindex", "1");
    const owned = () => listed(flat).map((id) => String(Number(id?.slice(1)) + 1));
    expect(listed(flat).length).toBeLessThan(60);
    expect(places(flat)).toEqual(owned());
    expect(places(flat)[0]).toBe("2");
    scrollBoxTo(screen.getByTestId("flat-scroll"), 10_000);
    await jump(200);
    expect(listed(flat)).toContain("d60");
    expect(places(flat)).toEqual(owned());
    expect(places(flat).at(-1)).toBe("61");

    const grouped = screen.getByRole("table", { name: "Deploys grouped" });
    expect(grouped).toHaveAttribute("aria-rowcount", "11");
    expect(places(grouped)).toEqual(["2", "3", "4", "5", "6", "7", "8", "9", "10", "11"]);
    await user.click(screen.getByRole("button", { name: "Next ›" }));
    expect(grouped).toHaveAttribute("aria-rowcount", "6");
    expect(places(grouped)).toEqual(["2", "3", "4", "5", "6"]);
    expect(
      within(grouped).getByRole("button", { name: "Collapse us" }).closest("tr")
    ).toHaveAttribute("aria-rowindex", "2");
  }));

test("a table whose rows are all one height counts the rows it has not drawn at that height", async () => {
  linesTall();
  draw(<Deploys pageSize={100} pager={null} rowHeight={LINE_PX} rows={manyDeploys(60)} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  const drawn = listed(table).length;
  expect(drawn).toBeLessThan(60);
  expect(table.querySelector<HTMLElement>("tbody > tr[aria-hidden]:last-child")?.style.height).toBe(
    `${(60 - drawn) * LINE_PX}px`
  );
});

test("a table told to draw every row draws all of its page, with no room kept for undrawn rows", async () => {
  linesTall();
  draw(<Deploys everyRow pageSize={100} pager={null} rowHeight={LINE_PX} rows={manyDeploys(60)} />);

  const table = await screen.findByRole("table", { name: "Deploys deploys" });
  expect(listed(table)).toHaveLength(60);
  expect(table.querySelector<HTMLElement>("tbody > tr[aria-hidden]:last-child")?.style.height).toBe(
    "0px"
  );
});

test("a nearest-edge hand-off waits for an undrawn row and places its measured control whole", () =>
  onFakeClock(async () => {
    linesTall(600);
    const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.matches("[data-testid='deploys-scroll']")) return new DOMRect(0, 0, 390, 600);
      if (this.matches("thead, th")) return new DOMRect(0, 0, 100, 60);
      if (this.textContent === "Roll back d54" && this.matches("button")) {
        const box = this.closest("[data-testid='deploys-scroll']");
        return new DOMRect(10, 60 + 53 * LINE_PX + 10 - (box?.scrollTop ?? 0), 60, 13);
      }
      return new DOMRect();
    });
    restores.push(() => rect.mockRestore());
    draw(
      <Deploys
        focusTarget="d54"
        pageSize={100}
        pager={null}
        rowHeight={LINE_PX}
        rows={manyDeploys(60)}
        trailingWidth={104}
      />
    );
    const box = screen.getByTestId("deploys-scroll");
    box.style.overflowY = "auto";
    Object.defineProperties(box, {
      clientWidth: { value: 390 },
      scrollHeight: { value: 60 + 60 * LINE_PX },
    });
    const drawRow = spyOn(box, "scrollTo").mockImplementation(() => {});
    const moves: number[] = [];
    const stopWatching = watchScrolls(({ element, how, with: args }) => {
      if (element === box && how === "scrollTop") moves.push(Number(args[0]));
    });
    const focus = spyOn(HTMLElement.prototype, "focus");
    restores.push(() => {
      drawRow.mockRestore();
      stopWatching();
      focus.mockRestore();
    });
    expect(screen.queryByRole("button", { name: "Roll back d54" })).not.toBeInTheDocument();
    act(() => screen.getByRole("button", { name: "Return to row" }).click());
    expect(drawRow).toHaveBeenCalledWith(expect.objectContaining({ top: 1560 }));
    expect(screen.queryByRole("button", { name: "Roll back d54" })).not.toBeInTheDocument();
    scrollBoxTo(box, 1560);
    const target = screen.getByRole("button", { name: "Roll back d54" });
    expect(target).toHaveFocus();
    expect(focus).toHaveBeenLastCalledWith({ preventScroll: true });
    expect(moves).toEqual([1560, 1603]);
    expect(target.getBoundingClientRect().bottom).toBe(600);
    await jump(200);
    expect(box.scrollTop).toBe(1603);
  }));

test("a reader who moves to another field before j's undrawn row is drawn keeps the focus and the words typed there", () =>
  onFakeClock(async () => {
    const user = userOnFakeClock();
    linesTall();
    draw(
      <KeymapProvider>
        <Scope />
        <Deploys pageSize={100} pager={null} rowHeight={LINE_PX} rows={manyDeploys(60)} />
        <input aria-label="Elsewhere" />
      </KeymapProvider>
    );
    const table = await screen.findByRole("table", { name: "Deploys deploys" });
    const box = screen.getByTestId("deploys-scroll");
    const scrollTo = spyOn(box, "scrollTo").mockImplementation(() => {});
    restores.push(() => scrollTo.mockRestore());
    const last = listed(table).at(-1);
    expect(listed(table).length, "the box drew every row, so none is left undrawn").toBeLessThan(
      60
    );
    const next = Number(last?.slice(1)) + 1;
    act(() => table.querySelector<HTMLElement>(`[data-deploy-row="${last}"]`)?.focus());
    await user.keyboard("j");
    expect(listed(table), "the box drew j's row at once").not.toContain(`d${next}`);
    const elsewhere = screen.getByRole<HTMLInputElement>("textbox", { name: "Elsewhere" });
    await user.click(elsewhere);
    await user.keyboard("ab");
    scrollBoxTo(box, (next - 1) * LINE_PX);
    await jump(200);
    expect(listed(table), "the scroll drew no row of j's").toContain(`d${next}`);
    expect(document.activeElement, "j's row took the focus from the other field").toBe(elsewhere);
    expect(elsewhere.value).toBe("ab");
  }));
