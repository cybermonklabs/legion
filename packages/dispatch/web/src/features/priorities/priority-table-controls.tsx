import type { BarActionProps } from "@legion/design/components/BarAction";
import { PLUS_GLYPH } from "@legion/design/components/bar-look";
import { ControlRow } from "@legion/design/components/ControlRow";
import { columnFilterChips } from "@legion/design/components/filter-chips";
import type { Table } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";

/**
 * The control bar a table of these pages draws its controls in (`ControlRow`), handed each
 * control as its props, as the project List hands its own (`features/project/issues-table-page.tsx`):
 * the search box first, the chips of the column filters that are on, the page's actions, the
 * columns menu, and the display menu at the bar's end carrying the grouping. The table has no
 * narrowing that is not one of its columns, so the bar draws no filter trigger: every column's
 * filter is set on its own header (`ColumnFilter`). Its chip is drawn here as well, whether the
 * column is shown or hidden, so a column the reader hid with the columns menu keeps its narrowing
 * in sight, and the chip's press takes it off; below 640 px of the bar's width the chips stand
 * behind one **+N more** in the bar's line, which lists them. What an action opens - the
 * priorities table's **New priority** form - the page draws under the bar, outside it. Every
 * control stands at the one height of a toolbar's controls from 1280 px up (the `toolbar` size).
 * A phone's box (`compact`) draws no column control: its one cell names every field whatever the
 * reader shows (`PRIORITY_PHONE_HIDDEN`), so a choice of columns there would change nothing the
 * reader sees.
 */
/** A typed toolbar action descriptor constructed into a `BarActionProps` inside `TableToolbar`. */
export interface TableToolbarAction {
  readonly icon?: "plus";
  readonly label: string;
  readonly onPress: () => void;
}

export function TableToolbar<Row>({
  actions,
  compact,
  searchLabel,
  table,
}: {
  /** The page's own actions, such as the priorities table's **New priority**. */
  actions?: readonly TableToolbarAction[];
  /** A phone's box (`useTableLayout`'s `compact`), which draws no column control. */
  compact: boolean;
  searchLabel: string;
  table: Table<Row>;
}): ReactNode {
  const [viewOpen, setViewOpen] = useState(false);
  const { globalFilter: search, grouping } = table.getState();
  const barActions: readonly BarActionProps[] | undefined = actions?.map((action) => ({
    icon: action.icon === "plus" ? PLUS_GLYPH : undefined,
    label: action.label,
    onPress: action.onPress,
  }));
  return (
    <ControlRow
      actions={barActions}
      chips={columnFilterChips(table.getAllLeafColumns())}
      columns={compact ? undefined : { columns: table.getAllLeafColumns() }}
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
