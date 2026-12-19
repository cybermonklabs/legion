import { expect, mock, test } from "bun:test";
import type { ColumnDef, VisibilityState } from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { ColumnsMenu } from "./ColumnsMenu";
import { COLUMN_WIDTH_STEP, type ColumnsMenuEntry, ColumnWidthRows } from "./column-width-rows";
import { getCoreRowModel } from "./DataTable";
import { createHeadlessTable } from "./markdown-table-model";

interface SampleRow {
  readonly id: string;
  readonly name: string;
  readonly owner: string;
}

const SAMPLE_ROWS: SampleRow[] = [{ id: "1", name: "Alpha", owner: "Ada" }];

const SAMPLE_COLUMNS: ColumnDef<SampleRow>[] = [
  { accessorKey: "id", enableHiding: false, header: "ID", id: "id" },
  { accessorKey: "name", header: "Name", id: "name" },
  { accessorKey: "owner", header: "Owner", id: "owner" },
];

function TanStackColumnsHarness(): ReactNode {
  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>({ owner: false });
  const table = createHeadlessTable({
    columns: SAMPLE_COLUMNS,
    data: SAMPLE_ROWS,
    getCoreRowModel: getCoreRowModel(),
    onColumnVisibilityChange: (updater) => {
      setColumnVisibility((prev) => (typeof updater === "function" ? updater(prev) : updater));
    },
    state: { columnVisibility },
  });
  return <ColumnsMenu columns={table.getAllLeafColumns()} />;
}

test("TanStack columns adapter lists only hideable columns and toggles their visibility checkboxes", async () => {
  const user = userEvent.setup();
  const view = render(<TanStackColumnsHarness />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    expect(trigger).toHaveAttribute("data-control", "columns-menu");
    await user.click(trigger);

    const checkboxes = screen.getAllByRole("checkbox");
    expect(checkboxes).toHaveLength(2);
    const nameBox = screen.getByRole("checkbox", { name: "Name" });
    const ownerBox = screen.getByRole("checkbox", { name: "Owner" });
    expect(screen.queryByRole("checkbox", { name: "ID" })).toBeNull();
    expect(nameBox).toBeChecked();
    expect(ownerBox).not.toBeChecked();

    await user.click(ownerBox);
    expect(ownerBox).toBeChecked();
    await user.click(nameBox);
    expect(nameBox).not.toBeChecked();
  } finally {
    view.unmount();
  }
});

test("plain-value entries render column width controls without checkboxes and fire callbacks on click", async () => {
  expect(COLUMN_WIDTH_STEP).toBe(24);
  const user = userEvent.setup();
  const narrower = mock(() => {});
  const wider = mock(() => {});
  const resetWidth = mock(() => {});
  const entries: ColumnsMenuEntry[] = [
    {
      id: "title",
      label: "Title",
      narrower: { onPress: narrower },
      resetWidth: { onPress: resetWidth },
      wider: { onPress: wider },
    },
    {
      id: "status",
      label: "Status",
      narrower: { onPress: () => {} },
      resetWidth: { onPress: () => {} },
      wider: { onPress: () => {} },
    },
  ];

  const view = render(<ColumnsMenu rows={() => <ColumnWidthRows entries={entries} />} />);
  try {
    await user.click(screen.getByRole("button", { name: "Columns" }));

    expect(screen.queryAllByRole("checkbox")).toHaveLength(0);
    expect(screen.getByText("Title")).toBeInTheDocument();
    expect(screen.getByText("Status")).toBeInTheDocument();

    const narrowBtn = screen.getByRole("button", { name: "Make Title narrower" });
    const wideBtn = screen.getByRole("button", { name: "Make Title wider" });
    const resetBtn = screen.getByRole("button", { name: "Title default width" });

    await user.click(narrowBtn);
    await user.click(wideBtn);
    await user.click(resetBtn);

    expect(narrower).toHaveBeenCalledTimes(1);
    expect(wider).toHaveBeenCalledTimes(1);
    expect(resetWidth).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

function StatefulWidthsMenu({
  onAction,
}: {
  readonly onAction: (action: string) => void;
}): ReactNode {
  const [width, setWidth] = useState<number | null>(120);
  const minWidth = 96;
  const entries: ColumnsMenuEntry[] = [
    {
      id: "alpha",
      label: "Alpha",
      narrower: {
        disabled: width !== null && width <= minWidth,
        onPress: () => {
          onAction("narrower");
          setWidth((current) => Math.max(minWidth, (current ?? 120) - COLUMN_WIDTH_STEP));
        },
      },
      resetWidth: {
        disabled: width === null,
        onPress: () => {
          onAction("reset");
          setWidth(null);
        },
      },
      wider: {
        onPress: () => {
          onAction("wider");
          setWidth((current) => (current ?? 120) + COLUMN_WIDTH_STEP);
        },
      },
    },
  ];
  return <ColumnsMenu rows={() => <ColumnWidthRows entries={entries} />} />;
}

test("held width controls stay focusable, ignore presses, and keep focus on the pressed button", async () => {
  const user = userEvent.setup();
  const actions: string[] = [];
  const view = render(<StatefulWidthsMenu onAction={(action) => actions.push(action)} />);
  try {
    await user.click(screen.getByRole("button", { name: "Columns" }));

    const narrowBtn = screen.getByRole("button", { name: "Make Alpha narrower" });
    const resetBtn = screen.getByRole("button", { name: "Alpha default width" });

    // One press drops width from 120 to the 96 px floor, making the button held while keeping focus.
    await user.click(narrowBtn);
    expect(actions).toEqual(["narrower"]);
    expect(narrowBtn).toHaveAttribute("aria-disabled", "true");
    expect(narrowBtn).not.toBeDisabled();
    expect(document.activeElement).toBe(narrowBtn);

    // Clicking or pressing Enter on the held button fires nothing and keeps focus on it.
    await user.click(narrowBtn);
    await user.keyboard("{Enter}");
    expect(actions).toEqual(["narrower"]);
    expect(document.activeElement).toBe(narrowBtn);

    // Resetting width makes Default held and keeps focus on the Default button.
    await user.click(resetBtn);
    expect(actions).toEqual(["narrower", "reset"]);
    expect(resetBtn).toHaveAttribute("aria-disabled", "true");
    expect(resetBtn).not.toBeDisabled();
    expect(document.activeElement).toBe(resetBtn);

    await user.click(resetBtn);
    expect(actions).toEqual(["narrower", "reset"]);
  } finally {
    view.unmount();
  }
});

test("keyboard Tab, arrow keys, Enter, and Escape traverse and operate width controls inside the menu", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  const entries: ColumnsMenuEntry[] = [
    {
      id: "first",
      label: "First",
      narrower: { onPress: () => calls.push("first:narrower") },
      resetWidth: { onPress: () => calls.push("first:reset") },
      wider: { onPress: () => calls.push("first:wider") },
    },
    {
      id: "second",
      label: "Second",
      narrower: { onPress: () => calls.push("second:narrower") },
      resetWidth: { onPress: () => calls.push("second:reset") },
      wider: { onPress: () => calls.push("second:wider") },
    },
  ];

  const view = render(<ColumnsMenu rows={() => <ColumnWidthRows entries={entries} />} />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    trigger.focus();
    await user.keyboard("{Enter}");

    const firstNarrow = screen.getByRole("button", { name: "Make First narrower" });
    const firstWide = screen.getByRole("button", { name: "Make First wider" });
    const firstReset = screen.getByRole("button", { name: "First default width" });
    const secondNarrow = screen.getByRole("button", { name: "Make Second narrower" });
    const secondWide = screen.getByRole("button", { name: "Make Second wider" });

    // Opening puts focus on the first control in the panel.
    expect(document.activeElement).toBe(firstNarrow);

    // Tab moves to the next control; Enter activates it.
    await user.tab();
    expect(document.activeElement).toBe(firstWide);
    await user.keyboard("{Enter}");
    expect(calls).toEqual(["first:wider"]);

    // ArrowRight moves to Default, ArrowLeft returns to Wider.
    await user.keyboard("{ArrowRight}");
    expect(document.activeElement).toBe(firstReset);
    await user.keyboard("{ArrowLeft}");
    expect(document.activeElement).toBe(firstWide);

    // ArrowDown moves to the matching Wider button on the next column row; Enter activates it.
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(secondWide);
    await user.keyboard("{Enter}");
    expect(calls).toEqual(["first:wider", "second:wider"]);

    // ArrowLeft moves to Second's narrower button; ArrowUp returns to First's narrower button.
    await user.keyboard("{ArrowLeft}");
    expect(document.activeElement).toBe(secondNarrow);
    await user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(firstNarrow);

    // Escape closes the panel and hands focus back to the Columns trigger.
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("button", { name: "Make First narrower" })).toBeNull();
    expect(document.activeElement).toBe(trigger);
  } finally {
    view.unmount();
  }
});
