import { afterEach, expect, test } from "bun:test";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { layOutBar } from "../__tests__/chips-line";
import { Chip } from "./Chip";
import { ColumnsMenu } from "./ColumnsMenu";
import type { ControlSize } from "./control-names";
import { type DataTableModel, type DataTableNames, useDataTable } from "./DataTable";
import { DisplayMenu } from "./DisplayMenu";
import { ControlRow } from "./list/ControlRow";
import { PanelTrigger } from "./PanelTrigger";
import { SearchBox } from "./SearchBox";
import { type LayoutColumns, useTableLayout } from "./table-layout";

// Spec v8, R2: "Each control takes its size from the page, comfortable or compact, as a value the
// page passes and never as a copy of the component". Each R8 row here draws one of the bar's
// controls at `compact` and at `comfortable`, and fails on what it draws, the classes of every
// element, which are the same where the size is not read.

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
    scope: "agents",
    select: { id: "deploys-select", keys: "x", label: "Select or deselect the focused deploy" },
  },
  linkAttribute: "data-deploy-link",
  rowAttribute: "data-deploy-row",
};

const DEPLOYS: Deploy[] = [
  { id: "d1", region: "eu", service: "billing" },
  { id: "d2", region: "us", service: "search" },
  { id: "d3", region: "eu", service: "ledger" },
];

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
