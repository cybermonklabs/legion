import { afterEach, expect, mock, test } from "bun:test";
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

import { MOUSE_CSS, SIZE_CSS, sizeUnder } from "../__tests__/control-size";
import { DEPLOY_NAMES, DEPLOY_NOUN } from "../__tests__/deploy-table";
import { openList, pickNamed, rows } from "../__tests__/list-picks";
import type { ControlSize, PageControlSize } from "./control-names";
import { useDataTable } from "./DataTable";
import { Pager } from "./Pager";
import { type LayoutColumns, useTableLayout } from "./table-layout";

/** A row that is not an issue: the pager counts whatever its table holds. */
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

/** Twelve deploys: three pages of five, two of ten, or one of every row. */
const DEPLOYS: Deploy[] = Array.from({ length: 12 }, (_, index) => ({
  id: `d${index + 1}`,
  service: `service ${index + 1}`,
}));

function PagedDeploys({ onPaged, size }: { onPaged?: () => void; size?: ControlSize }): ReactNode {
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
    onPaginationChange: (update) => {
      onPaged?.();
      setPagination(update);
    },
    onSortingChange: setSorting,
    rows: DEPLOYS,
    state,
    viewKey: JSON.stringify(state),
  });
  return (
    <Pager
      allRows={ALL_ROWS}
      noun={DEPLOY_NOUN}
      pageSizes={[5, 10, ALL_ROWS]}
      size={size}
      table={model.table}
      testId="deploys-pager"
    />
  );
}

afterEach(() => {
  localStorage.clear();
});

test("the pager's steps and its Rows per page take the page's size: the comfortable padding and 44 px by default, the compact padding with 44 px given up from md", () => {
  const view = render(<PagedDeploys />);
  const drawn = (css: string) =>
    [
      screen.getByRole("button", { name: "‹ Previous" }),
      screen.getByRole("button", { name: "Next ›" }),
      screen.getByRole("button", { name: pickNamed("Rows per page") }),
    ].map((control) => sizeUnder(control, css));
  try {
    const comfortable = { minHeight: "44px", padding: "8px 12px 8px 12px" };
    expect(drawn(SIZE_CSS)).toMatchObject([comfortable, comfortable, comfortable]);
    expect(drawn(`${SIZE_CSS}${MOUSE_CSS}`)).toMatchObject([comfortable, comfortable, comfortable]);
    view.rerender(<PagedDeploys size="compact" />);
    const finger = { minHeight: "44px", padding: "4px 8px 4px 8px" };
    expect(drawn(SIZE_CSS)).toMatchObject([finger, finger, finger]);
    const mouse = { minHeight: "32px", padding: "4px 8px 4px 8px" };
    expect(drawn(`${SIZE_CSS}${MOUSE_CSS}`)).toMatchObject([mouse, mouse, mouse]);
  } finally {
    view.unmount();
  }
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

// A `<select>` set to the value it holds fires no change when that value is picked again. The
// list opens on the size a page holds, so Enter at once picks that size, and the table is asked
// for no new pagination: it neither builds new pages nor tells its page to write them.
test("a pick of the size a page holds sets nothing", async () => {
  const user = userEvent.setup();
  const paged = mock();
  const view = render(<PagedDeploys onPaged={paged} />);
  try {
    const trigger = screen.getByRole("button", { name: pickNamed("Rows per page") });
    await openList(user, "Rows per page");
    paged.mockClear();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(paged).not.toHaveBeenCalled();
    expect(trigger).toHaveTextContent("5 per page");
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// --- Pages the server counts (dispatch://INFRA-6935, content PG-2, PG-8, O11 and O13) ---------

/** Tailwind's preflight, which takes every element's padding to 0 under the utilities, then its
 *  definitions of what the page size draws with a coarse pointer (`min-h-9`) and, read after it
 *  as Tailwind orders its variants, what a fine pointer adds (`pointer-fine:min-h-7`), written
 *  without the media query happy-dom does not read, as `MOUSE_CSS` writes `md:`. */
const PAGE_FINGER_CSS = `*{padding:0}${SIZE_CSS}.min-h-9{min-height:2.25rem}`;
const PAGE_MOUSE_CSS = `${PAGE_FINGER_CSS}${String.raw`.pointer-fine\:min-h-7{min-height:1.75rem}`}`;

function CountedPages({
  busy = false,
  last = false,
  onNext = () => undefined,
  onPrevious = () => undefined,
  size,
}: {
  busy?: boolean;
  last?: boolean;
  onNext?: () => void;
  onPrevious?: () => void;
  size?: PageControlSize;
}): ReactNode {
  return (
    <Pager
      counted={{
        busy,
        canNext: !last,
        canPrevious: true,
        count: last ? "Threads 861–880 of 880" : "Threads 21–40 of 880",
        onNext,
        onPrevious,
        page: last ? 44 : 2,
        pages: 44,
      }}
      size={size}
      testId="threads-pager"
    />
  );
}

test("pages the server counts read the host's count, ‹ Previous, Page p of q and Next › in one run, with no page-size pick", async () => {
  const user = userEvent.setup();
  const onNext = mock();
  const onPrevious = mock();
  const view = render(<CountedPages onNext={onNext} onPrevious={onPrevious} />);
  try {
    const pager = screen.getByTestId("threads-pager");
    expect(pager).toHaveAttribute("data-control", "pager");
    expect(Array.from(pager.children, (part) => part.textContent)).toEqual([
      "Threads 21–40 of 880",
      "‹ Previous",
      "Page 2 of 44",
      "Next ›",
    ]);
    // No page-size pick: the two steps are its only controls.
    expect(
      within(pager)
        .getAllByRole("button")
        .map((step) => step.textContent)
    ).toEqual(["‹ Previous", "Next ›"]);
    // One run from the line's start: nothing pushed to its end.
    expect(pager.querySelector(".ml-auto")).toBeNull();
    // Under 400 px of the line's own width the count takes a line of its own, above the rest.
    expect(pager).toHaveClass("@container");
    expect(within(pager).getByText("Threads 21–40 of 880")).toHaveClass("@max-[25rem]:w-full");
    await user.click(screen.getByRole("button", { name: "Next ›" }));
    await user.click(screen.getByRole("button", { name: "‹ Previous" }));
    expect(onNext).toHaveBeenCalledTimes(1);
    expect(onPrevious).toHaveBeenCalledTimes(1);
    for (const step of within(pager).getAllByRole("button")) {
      expect(step).not.toHaveAttribute("aria-busy");
    }

    // On the last page Next is held and steps nowhere; while a step reads, both say so.
    view.rerender(<CountedPages busy last onNext={onNext} />);
    expect(within(pager).getByText("Page 44 of 44")).toBeInTheDocument();
    const next = screen.getByRole("button", { name: "Next ›" });
    expect(next).toHaveAttribute("aria-disabled", "true");
    await user.click(next);
    expect(onNext).toHaveBeenCalledTimes(1);
    for (const step of within(pager).getAllByRole("button")) {
      expect(step).toHaveAttribute("aria-busy", "true");
    }
  } finally {
    view.unmount();
  }
});

test("the counted pager's steps take the page's control height: 36 px with a finger, 28 px with a mouse, with no padding above or below their words, the comfortable 44 px where no size is passed", () => {
  const view = render(<CountedPages size="page" />);
  const drawn = (css: string) =>
    [
      screen.getByRole("button", { name: "‹ Previous" }),
      screen.getByRole("button", { name: "Next ›" }),
    ].map((step) => sizeUnder(step, css));
  try {
    // No padding above or below the words, so a bordered step holds its 20 px line within
    // 28 px (dispatch://INFRA-6935, the audit at 3840 px drew 30 px).
    const finger = { minHeight: "36px", padding: "0px 12px 0px 12px" };
    expect(drawn(PAGE_FINGER_CSS)).toMatchObject([finger, finger]);
    const mouse = { minHeight: "28px", padding: "0px 12px 0px 12px" };
    expect(drawn(PAGE_MOUSE_CSS)).toMatchObject([mouse, mouse]);
    // The 44 px press square under a coarse pointer, which takes no room (`ds-control`).
    expect(screen.getByRole("button", { name: "Next ›" })).toHaveClass("ds-control");
    view.rerender(<CountedPages />);
    const comfortable = { minHeight: "44px", padding: "8px 12px 8px 12px" };
    expect(drawn(PAGE_MOUSE_CSS)).toMatchObject([comfortable, comfortable]);
    expect(screen.getByRole("button", { name: "Next ›" })).not.toHaveClass("ds-control");
  } finally {
    view.unmount();
  }
});
