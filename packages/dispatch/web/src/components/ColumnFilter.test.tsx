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

import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { optionNames } from "../__tests__/list-picks";
import { ColumnFilter, type ColumnFilterProps } from "./ColumnFilter";
import { useDataTable } from "./DataTable";
import { type LayoutColumns, useTableLayout } from "./table-layout";

interface Deploy {
  id: string;
  region: string;
  service: string;
}

const COLUMNS: ColumnDef<Deploy>[] = [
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
  ids: ["service", "region"],
  rowAttribute: "data-deploy-row",
};

const DEPLOYS: Deploy[] = [
  { id: "d1", region: "eu", service: "billing" },
  { id: "d2", region: "us", service: "search" },
];

const COUNTS: ReadonlyMap<string, number> = new Map([
  ["eu", 1],
  ["us", 1],
]);

function Funnels({
  counted,
  open,
}: {
  counted?: ColumnFilterProps<Deploy>["counted"];
  open?: string;
}): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: 25 });
  const layout = useTableLayout("funnels", LAYOUT_COLUMNS);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  const { table } = useDataTable<Deploy>({
    columns: COLUMNS,
    getRowId: (row) => row.id,
    layout,
    names: DEPLOY_NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: DEPLOYS,
    state,
    viewKey: JSON.stringify(state),
  });
  return table
    .getAllLeafColumns()
    .map((column) => (
      <ColumnFilter
        column={column}
        counted={counted}
        counts={COUNTS}
        key={column.id}
        noun={DEPLOY_NOUN}
        onOpenChange={() => undefined}
        open={column.id === open}
        unloaded={[]}
      />
    ));
}

afterEach(() => {
  localStorage.clear();
});

test("a value filter whose counts nothing has counted yet draws no count beside a value, and the counts once they are counted", () => {
  const regions = () => optionNames(screen.getByRole("listbox", { name: "Region options" }));
  const view = render(<Funnels counted={false} open="region" />);
  try {
    expect(regions()).toEqual(["eu", "us"]);
    view.rerender(<Funnels counted open="region" />);
    expect(regions()).toEqual(["eu, 1 deploy", "us, 1 deploy"]);
  } finally {
    view.unmount();
  }
});

test("a value filter draws a count beside each value it is told is counted, and none beside the rest", () => {
  const view = render(<Funnels counted={(value) => value === "eu"} open="region" />);
  try {
    expect(optionNames(screen.getByRole("listbox", { name: "Region options" }))).toEqual([
      "eu, 1 deploy",
      "us",
    ]);
  } finally {
    view.unmount();
  }
});
