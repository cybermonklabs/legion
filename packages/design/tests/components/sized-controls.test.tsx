declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    "sample-table": true;
  }
}

import { afterEach, expect, test } from "bun:test";
import { BarAction } from "@legion/design/components/BarAction";
import { Chip } from "@legion/design/components/Chip";
import { ColumnFilter } from "@legion/design/components/ColumnFilter";
import { ColumnsMenu } from "@legion/design/components/ColumnsMenu";
import { ControlRow } from "@legion/design/components/ControlRow";
import type { ControlSize } from "@legion/design/components/control-names";
import {
  DataTable,
  type DataTableModel,
  type DataTableNames,
  type RowNoun,
  useDataTable,
} from "@legion/design/components/DataTable";
import { DisplayMenu } from "@legion/design/components/DisplayMenu";
import { MoreMenu } from "@legion/design/components/MoreMenu";
import { Pager } from "@legion/design/components/Pager";
import { PanelTrigger } from "@legion/design/components/PanelTrigger";
import { SearchBox } from "@legion/design/components/SearchBox";
import { SegmentedControl } from "@legion/design/components/SegmentedControl";
import { SelectionBar } from "@legion/design/components/SelectionBar";
import { type LayoutColumns, useTableLayout } from "@legion/design/components/table-layout";
import { layOutBar } from "@legion/design/testing/chips-line";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

// INFRA-3135, round 24 (the tester's, from the architect's goal red team of 2026-11-22T11:06Z):
// spec v8, R2, "Each control takes its size from the page, comfortable or compact, as a value the
// page passes and never as a copy of the component". `SearchBox`, `PanelTrigger`, `Chip`,
// `ColumnsMenu` and `ControlRow` take `size`, and so do `Pager`, `SelectionBar`, `ColumnFilter`
// and `DataTable`: each test here draws one of these four at `compact` and at `comfortable`, and
// fails on what it draws, the classes of every element, which are the same where the size is not
// read.

interface Deploy {
  id: string;
  region: string;
  service: string;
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
  { accessorFn: (row) => row.region, filterFn: "arrIncludesSome", header: "Region", id: "region" },
];

const LAYOUT_COLUMNS: LayoutColumns = {
  ids: ["deploy", "service", "region"],
  rowAttribute: "data-deploy-row",
};

const NAMES: DataTableNames = {
  groupAttribute: "data-deploy-group",
  keymap: {
    next: { id: "deploys-next", keys: "j", label: "Next deploy" },
    open: { id: "deploys-open", keys: "o", label: "Open deploy" },
    openOnEnter: { id: "deploys-open-enter", keys: "Enter", label: "Open the focused deploy" },
    previous: { id: "deploys-previous", keys: "k", label: "Previous deploy" },
    scope: "sample-table",
    select: { id: "deploys-select", keys: "x", label: "Select or deselect the focused deploy" },
  },
  linkAttribute: "data-deploy-link",
  rowAttribute: "data-deploy-row",
};

const NOUN: RowNoun = {
  group: { many: "groups", one: "group" },
  line: { many: "rows", one: "row" },
  many: "deploys",
  one: "deploy",
};

const DEPLOYS: Deploy[] = [
  { id: "d1", region: "eu", service: "billing" },
  { id: "d2", region: "us", service: "search" },
  { id: "d3", region: "eu", service: "ledger" },
];

const COUNTS: ReadonlyMap<string, number> = new Map([
  ["eu", 2],
  ["us", 1],
]);

function useDeploys(): DataTableModel<Deploy> {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: 2 });
  const layout = useTableLayout("sized-controls", LAYOUT_COLUMNS);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  return useDataTable<Deploy>({
    columns: COLUMNS,
    getRowId: (row) => row.id,
    layout,
    names: NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: DEPLOYS,
    state,
    viewKey: JSON.stringify(state),
  });
}

function PagerAt({ size }: { size: ControlSize }): ReactNode {
  const model = useDeploys();
  return (
    <Pager noun={NOUN} pageSizes={[2, 10]} size={size} table={model.table} testId="deploys-pager" />
  );
}

function ColumnFiltersAt({ size }: { size: ControlSize }): ReactNode {
  const model = useDeploys();
  return (
    <>
      {(["service", "region"] as const).map((id) => {
        const column = model.table.getColumn(id);
        if (column === undefined) throw new Error(`the deploys table has no ${id} column`);
        return (
          <ColumnFilter
            column={column}
            counts={COUNTS}
            key={id}
            noun={NOUN}
            onOpenChange={() => undefined}
            open={false}
            size={size}
            unloaded={[]}
          />
        );
      })}
    </>
  );
}

function DataTableAt({ size }: { size: ControlSize }): ReactNode {
  const model = useDeploys();
  const [openFilter, setOpenFilter] = useState<string>();
  return (
    <DataTable
      empty="No deploys match."
      filterCounts={COUNTS}
      label="Deploys"
      model={model}
      noun={NOUN}
      onOpenFilterChange={setOpenFilter}
      openFilter={openFilter}
      pager={{ pageSizes: [2, 10], testId: "deploys-pager" }}
      renderGroup={({ entry: { row }, index, measure }) => (
        <tr data-index={index} ref={measure}>
          <td>{String(row.groupingValue)}</td>
        </tr>
      )}
      renderRow={({ row, index, measure }) => (
        <tr data-deploy-row={row.id} data-index={index} ref={measure} tabIndex={-1}>
          <td>{row.original.service}</td>
        </tr>
      )}
      scrollTestId="deploys-scroll"
      size={size}
    />
  );
}

afterEach(() => {
  localStorage.clear();
});

/** Every element `tree` draws, in order, by its tag and its classes. Read from the render's own
 *  container, which is taken out of the document afterwards, so a second render reads none of
 *  the first's. */
function drawnClasses(tree: ReactNode): string[] {
  const view = render(tree);
  try {
    return [...view.container.querySelectorAll("*")].map(
      (element) => `${element.tagName.toLowerCase()} ${element.getAttribute("class") ?? ""}`
    );
  } finally {
    view.unmount();
    view.container.remove();
  }
}

test("R2: the Pager takes its size from the page - compact and comfortable draw different classes", () => {
  expect(drawnClasses(<PagerAt size="compact" />)).not.toEqual(
    drawnClasses(<PagerAt size="comfortable" />)
  );
});

test("R2: the SelectionBar takes its size from the page - compact and comfortable draw different classes", () => {
  const bar = (size: ControlSize) => (
    <SelectionBar count={2} label="Selected rows" marked={() => []} size={size}>
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  expect(drawnClasses(bar("compact"))).not.toEqual(drawnClasses(bar("comfortable")));
});

test("R2: the ColumnFilter takes its size from the page - compact and comfortable draw different classes", () => {
  expect(drawnClasses(<ColumnFiltersAt size="compact" />)).not.toEqual(
    drawnClasses(<ColumnFiltersAt size="comfortable" />)
  );
});

test("R2: the DataTable takes its size from the page - compact and comfortable draw different classes", () => {
  expect(drawnClasses(<DataTableAt size="compact" />)).not.toEqual(
    drawnClasses(<DataTableAt size="comfortable" />)
  );
});

// Include controls that only appear for certain layouts, such as +N more.

const ICON = <svg aria-hidden="true" />;

function ColumnsMenuAt({ size }: { size: ControlSize }): ReactNode {
  const model = useDeploys();
  return <ColumnsMenu columns={model.table.getAllLeafColumns()} size={size} />;
}

/** Each control the bar draws, drawn alone at `size`. */
const BAR_CONTROLS: readonly (readonly [string, (size: ControlSize) => ReactNode])[] = [
  [
    "SearchBox",
    (size) => <SearchBox label="Search" onChange={() => undefined} size={size} value="" />,
  ],
  [
    "PanelTrigger",
    (size) => (
      <PanelTrigger label="Filter" onOpenChange={() => undefined} open={false} size={size}>
        {() => null}
      </PanelTrigger>
    ),
  ],
  [
    "DisplayMenu",
    (size) => (
      <DisplayMenu
        label="View"
        onOpenChange={() => undefined}
        open={false}
        sections={[]}
        size={size}
      />
    ),
  ],
  ["ColumnsMenu", (size) => <ColumnsMenuAt size={size} />],
  [
    "Chip",
    (size) => (
      <Chip onClick={() => undefined} size={size}>
        Needs you
      </Chip>
    ),
  ],
  [
    "SegmentedControl",
    (size) => (
      <SegmentedControl
        label="Layout"
        onChange={() => undefined}
        parts={[
          { label: "Table", value: "table" },
          { label: "Board", value: "board" },
        ]}
        size={size}
        value="table"
      />
    ),
  ],
  [
    "BarAction",
    (size) => <BarAction icon={ICON} label="Upload" onPress={() => undefined} size={size} />,
  ],
  [
    "MoreMenu",
    (size) => (
      <MoreMenu
        actions={[{ icon: ICON, label: "Mark all read", onPress: () => undefined }]}
        size={size}
      />
    ),
  ],
];

test.each(BAR_CONTROLS)(
  "R8: the %s takes its size from the page - compact and comfortable draw different classes",
  (_name, draw) => {
    expect(drawnClasses(draw("compact"))).not.toEqual(drawnClasses(draw("comfortable")));
  }
);

test("Clear filters, More and +N more are in the bar's height scope at either size", () => {
  const inBar = (name: string) =>
    expect(
      screen.getByRole("button", { name }).closest('[data-control="control-row"]')
    ).not.toBeNull();
  for (const size of ["compact", "comfortable"] as const) {
    // Wide, with something to clear and an action kept in More.
    const wide = render(
      <ControlRow
        actions={[{ icon: ICON, label: "Mark all read", more: true, onPress: () => undefined }]}
        chips={[{ label: "Needs you", remove: () => undefined }]}
        clear={() => undefined}
        size={size}
        trigger={{
          children: () => null,
          count: 1,
          label: "Filters",
          onOpenChange: () => undefined,
          open: false,
        }}
      />
    );
    try {
      inBar("Clear filters");
      inBar("More");
    } finally {
      wide.unmount();
    }
    // Narrow, with chips and no trigger: one `+N more` stands in the line.
    const restoreLayout = layOutBar({ width: 390 });
    const narrow = render(
      <ControlRow
        chips={[
          { label: "Owner: alice", remove: () => undefined },
          { label: "State: live", remove: () => undefined },
        ]}
        size={size}
      />
    );
    try {
      inBar("2 more filters");
      expect(screen.getByRole("button", { name: "2 more filters" }).parentElement).toHaveClass(
        "shrink-0"
      );
    } finally {
      narrow.unmount();
      restoreLayout();
    }
  }
});
