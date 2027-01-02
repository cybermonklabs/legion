import { afterEach, expect, test } from "bun:test";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { openList, pickNamed, rows } from "../__tests__/list-picks";
import { useDataTable } from "./DataTable";
import { Pager } from "./Pager";
import { type LayoutColumns, useTableLayout } from "./table-layout";

interface Deploy {
  id: string;
  service: string;
}

const COLUMNS: ColumnDef<Deploy>[] = [
  { accessorFn: (row) => row.id, header: "Deploy", id: "deploy" },
  { accessorFn: (row) => row.service, header: "Service", id: "service" },
];

const LAYOUT_COLUMNS: LayoutColumns = {
  ids: ["deploy", "service"],
  rowAttribute: "data-deploy-row",
};

const ALL_ROWS = Number.MAX_SAFE_INTEGER;

const DEPLOYS: Deploy[] = Array.from({ length: 12 }, (_, index) => ({
  id: `d${index + 1}`,
  service: `service ${index + 1}`,
}));

function PagedDeploys({
  loading,
  rows: deploys = DEPLOYS,
  total,
  unread,
}: {
  loading?: boolean;
  rows?: Deploy[];
  total?: false;
  unread?: string;
}): ReactNode {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize: 5 });
  const layout = useTableLayout("paged-deploys", LAYOUT_COLUMNS);
  const state = { columnFilters, globalFilter, grouping, pagination, sorting };
  const model = useDataTable<Deploy>({
    columns: COLUMNS,
    getRowId: (row) => row.id,
    layout,
    names: DEPLOY_NAMES,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onGroupingChange: setGrouping,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: deploys,
    state,
    viewKey: JSON.stringify(state),
  });
  return (
    <Pager
      allRows={ALL_ROWS}
      loading={loading}
      noun={DEPLOY_NOUN}
      pageSizes={[5, 10, ALL_ROWS]}
      table={model.table}
      testId="deploys-pager"
      total={total}
      unread={unread}
    />
  );
}

afterEach(() => {
  localStorage.clear();
});

test("Rows per page opens a list whose text box narrows the page sizes, and a pick sets how many rows a page holds", async () => {
  const user = userEvent.setup();
  const view = render(<PagedDeploys />);
  try {
    const pager = screen.getByTestId("deploys-pager");
    expect(within(pager).getByText("Rows 1–5 of 12")).toBeInTheDocument();
    expect(within(pager).getByText("Page 1 of 3")).toBeInTheDocument();
    const trigger = screen.getByRole("button", { name: pickNamed("Rows per page") });
    expect(trigger).toHaveTextContent("5 per page");

    const list = await openList(user, "Rows per page");
    expect(rows(list)).toEqual(["✓5 per page", "10 per page", "All rows"]);
    const search = screen.getByRole("combobox", { name: "Search page sizes" });
    expect(search).toHaveFocus();
    await user.type(search, "10");
    expect(rows(list)).toEqual(["10 per page"]);
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(within(pager).getByText("Rows 1–10 of 12")).toBeInTheDocument();
    expect(within(pager).getByText("Page 1 of 2")).toBeInTheDocument();
    expect(trigger).toHaveTextContent("10 per page");
    expect(trigger).toHaveFocus();

    const sizes = await openList(user, "Rows per page");
    await user.click(within(sizes).getByRole("option", { name: "All rows" }));
    expect(within(pager).getByText("All 12 rows")).toBeInTheDocument();
    expect(within(pager).getByText("Page 1 of 1")).toBeInTheDocument();
    expect(trigger).toHaveTextContent("All rows");
  } finally {
    view.unmount();
  }
});

test("a pager whose rows are counted elsewhere says its place and no total", () => {
  render(<PagedDeploys total={false} />);
  const pager = screen.getByTestId("deploys-pager");
  expect(within(pager).getByText("Rows 1–5")).toBeInTheDocument();
  expect(within(pager).getByText("Page 1 of 3")).toBeInTheDocument();
  expect(pager).not.toHaveTextContent("12");
});

test("a step the pager refuses says which end of the pages it is at, and the other step says nothing", async () => {
  const user = userEvent.setup();
  const view = render(<PagedDeploys rows={DEPLOYS.slice(0, 10)} />);
  try {
    const previous = screen.getByRole("button", { name: "‹ Previous" });
    const next = screen.getByRole("button", { name: "Next ›" });
    expect(previous).toHaveAccessibleDescription("This is the first page.");
    expect(previous).not.toHaveAttribute("aria-busy");
    expect(next).not.toHaveAccessibleDescription();

    await user.click(next);

    expect(screen.getByText("Page 2 of 2")).toBeInTheDocument();
    expect(next).toHaveFocus();
    expect(next).toHaveAccessibleDescription("This is the last page.");
    expect(next).not.toHaveAttribute("aria-busy");
    expect(previous).not.toHaveAccessibleDescription();
  } finally {
    view.unmount();
  }
});

test("Next is busy while the rows after its page are being read, and says so when they could not be", () => {
  const read = DEPLOYS.slice(0, 5);
  const view = render(<PagedDeploys loading rows={read} />);
  try {
    const next = screen.getByRole("button", { name: "Next ›" });
    expect(next).toHaveAttribute("aria-busy", "true");
    expect(next).toHaveAttribute("aria-disabled", "true");
    expect(next).not.toHaveAccessibleDescription();

    view.rerender(<PagedDeploys loading rows={read} unread="Could not load deploys." />);

    expect(next).not.toHaveAttribute("aria-busy");
    expect(next).toHaveAttribute("aria-disabled", "true");
    expect(next).toHaveAccessibleDescription("Could not load deploys.");

    view.rerender(<PagedDeploys rows={DEPLOYS} />);

    expect(next).not.toHaveAttribute("aria-busy");
    expect(next).not.toHaveAttribute("aria-disabled");
  } finally {
    view.unmount();
  }
});
