import { expect, test } from "bun:test";
import { getCoreRowModel, useReactTable, type VisibilityState } from "@tanstack/react-table";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { ColumnsMenu } from "./ColumnsMenu";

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
