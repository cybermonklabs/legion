import type { Table } from "@tanstack/react-table";
import { type ReactNode, type Ref, useState } from "react";
import type { BarActionProps } from "./BarAction";
import { ColumnsMenu } from "./ColumnsMenu";
import { columnFilterChips } from "./filter-chips";
import { ControlRow } from "./list/ControlRow";
import type { SegmentedControlProps } from "./SegmentedControl";

export function TableToolbar<Row>({
  actions,
  columnsMenu = false,
  searchHint,
  searchLabel,
  searchRef,
  segments,
  table,
}: {
  readonly actions?: readonly BarActionProps[] | undefined;
  readonly columnsMenu?: boolean;
  readonly searchHint?: string | undefined;
  readonly searchLabel: string;
  readonly searchRef?: Ref<HTMLInputElement>;
  readonly segments?: SegmentedControlProps | undefined;
  readonly table: Table<Row>;
}): ReactNode {
  const [viewOpen, setViewOpen] = useState(false);
  const { globalFilter: search, grouping } = table.getState();
  const columns = table.getAllLeafColumns();
  const groups = columns.filter((column) => column.getCanGroup());
  return (
    <ControlRow
      actions={actions}
      chips={columnFilterChips(columns)}
      columns={columnsMenu ? { columns, Menu: ColumnsMenu } : undefined}
      display={
        groups.length === 0
          ? undefined
          : {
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
                    ...groups.map((column) => ({
                      label: String(column.columnDef.header),
                      value: column.id,
                    })),
                  ],
                  value: grouping[0] ?? "",
                },
              ],
            }
      }
      search={{
        hint: searchHint,
        label: searchLabel,
        onChange: (value) => table.setGlobalFilter(value),
        placeholder: searchLabel,
        ref: searchRef,
        value: search,
      }}
      size="toolbar"
      switch={segments}
    />
  );
}
