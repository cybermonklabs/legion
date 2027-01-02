import { expect, test } from "bun:test";
import { getCoreRowModel, useReactTable, type VisibilityState } from "@tanstack/react-table";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { ColumnsMenu } from "./ColumnsMenu";
import { ColumnWidthRows } from "./column-width-rows";

const COLUMNS = [
  { accessorKey: "key", enableHiding: false, header: "Key", id: "key" },
  { accessorKey: "status", header: "Status", id: "status" },
  { accessorKey: "updated", header: "Updated", id: "updated" },
];

const NO_ROWS: Record<string, string>[] = [];

function Columns(): ReactNode {
  const [columnVisibility, onColumnVisibilityChange] = useState<VisibilityState>({});
  const table = useReactTable({
    columns: COLUMNS,
    data: NO_ROWS,
    getCoreRowModel: getCoreRowModel(),
    onColumnVisibilityChange,
    state: { columnVisibility },
  });
  return (
    <>
      <ColumnsMenu columns={table.getAllLeafColumns()} />
      <output>
        {table
          .getVisibleLeafColumns()
          .map((column) => column.id)
          .join(" ")}
      </output>
    </>
  );
}

test("the Columns menu offers each column that can be hidden, and its boxes answer the pointer and Space but not Enter", async () => {
  const user = userEvent.setup();
  const view = render(<Columns />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    expect(screen.queryByRole("checkbox", { name: "Key" })).not.toBeInTheDocument();
    const status = screen.getByRole("checkbox", { name: "Status" });
    const updated = screen.getByRole("checkbox", { name: "Updated" });
    expect(screen.getAllByRole("checkbox")).toHaveLength(2);
    expect(screen.getAllByRole("button")).toEqual([trigger]);
    expect(status).toHaveFocus();
    expect(status).toBeChecked();

    await user.keyboard(" ");
    expect(status).not.toBeChecked();
    expect(status).toHaveFocus();
    expect(screen.getByRole("status")).toHaveTextContent("key updated");

    await user.keyboard("{Enter}");
    expect(status).not.toBeChecked();
    expect(status).toHaveFocus();

    await user.tab();
    expect(updated).toHaveFocus();
    await user.click(screen.getByText("Status"));
    expect(status).toBeChecked();
    expect(screen.getByRole("status")).toHaveTextContent("key status updated");

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the Columns menu takes its open state from the caller", async () => {
  const user = userEvent.setup();
  const changes: boolean[] = [];
  const rows = () => <div>Column widths</div>;
  const onOpenChange = (open: boolean) => changes.push(open);
  const view = render(<ColumnsMenu onOpenChange={onOpenChange} open rows={rows} />);
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    expect(screen.getByRole("dialog", { name: "Columns" })).toHaveTextContent("Column widths");
    await user.keyboard("{Escape}");
    expect(changes).toEqual([false]);
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeInTheDocument();
    view.rerender(<ColumnsMenu onOpenChange={onOpenChange} open={false} rows={rows} />);
    expect(screen.queryByRole("dialog", { name: "Columns" })).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a Markdown table's Columns menu gives each column three width controls", async () => {
  const user = userEvent.setup();
  const view = render(
    <ColumnsMenu
      rows={() => (
        <ColumnWidthRows
          entries={["Kind", "Owner"].map((label) => ({
            id: label,
            label,
            narrower: { onPress() {} },
            resetWidth: { onPress() {} },
            wider: { onPress() {} },
          }))}
        />
      )}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "Columns" }));
    const dialog = screen.getByRole("dialog", { name: "Columns" });
    expect(within(dialog).queryByRole("checkbox")).not.toBeInTheDocument();
    const rows = Array.from(dialog.querySelectorAll<HTMLElement>("[data-columns-menu-entry]"));
    expect(
      rows.map((row) =>
        within(row)
          .getAllByRole("button")
          .map((button) => button.getAttribute("aria-label"))
      )
    ).toEqual([
      ["Make Kind narrower", "Make Kind wider", "Kind default width"],
      ["Make Owner narrower", "Make Owner wider", "Owner default width"],
    ]);
  } finally {
    view.unmount();
  }
});

test("a column at its minimum keeps Narrower in the Tab order without accepting a press", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const view = render(
    <ColumnsMenu
      rows={() => (
        <ColumnWidthRows
          entries={[
            {
              id: "kind",
              label: "Kind",
              narrower: { disabled: true, onPress: () => presses.push("narrower") },
              resetWidth: { onPress: () => presses.push("reset") },
              wider: { onPress: () => presses.push("wider") },
            },
          ]}
        />
      )}
    />
  );
  try {
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.tab();
    expect(trigger).toHaveFocus();
    await user.keyboard("{Enter}");
    const narrower = screen.getByRole("button", { name: "Make Kind narrower" });
    const wider = screen.getByRole("button", { name: "Make Kind wider" });
    expect(narrower).toHaveAttribute("aria-disabled", "true");
    expect(narrower).toHaveFocus();
    await user.tab();
    expect(wider).toHaveFocus();
    await user.tab({ shift: true });
    expect(narrower).toHaveFocus();
    await user.keyboard("{Enter}{ArrowRight}{Enter}");
    expect(wider).toHaveFocus();
    expect(presses).toEqual(["wider"]);
  } finally {
    view.unmount();
  }
});
