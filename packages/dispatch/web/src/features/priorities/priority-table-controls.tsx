import type { Table } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import type { BarActionProps } from "../../components/BarAction";
import { ColumnsMenu } from "../../components/ColumnsMenu";
import { columnFilterChips } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";

export function TableToolbar<Row>({
  actions,
  compact,
  searchLabel,
  table,
}: {
  actions?: readonly BarActionProps[];
  compact: boolean;
  searchLabel: string;
  table: Table<Row>;
}): ReactNode {
  const [viewOpen, setViewOpen] = useState(false);
  const { globalFilter: search, grouping } = table.getState();
  return (
    <ControlRow
      actions={actions}
      chips={columnFilterChips(table.getAllLeafColumns())}
      columns={compact ? undefined : { columns: table.getAllLeafColumns(), Menu: ColumnsMenu }}
      display={{
        label: "View",
        onOpenChange: setViewOpen,
        open: viewOpen,
        sections: [
          {
            id: "group",
            label: "Group by",
            onChange: (next) => {
              table.setGrouping(next ? [next] : []);
              table.setExpanded(true);
            },
            options: [
              { label: "Nothing", value: "" },
              ...table
                .getAllLeafColumns()
                .filter((column) => column.getCanGroup())
                .map((column) => ({ label: String(column.columnDef.header), value: column.id })),
            ],
            value: grouping[0] ?? "",
          },
        ],
      }}
      search={{
        label: searchLabel,
        onChange: (value) => table.setGlobalFilter(value),
        placeholder: searchLabel,
        value: search,
      }}
      size="toolbar"
    />
  );
}
