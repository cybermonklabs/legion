import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { Checkbox } from "./Checkbox";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

export interface ColumnsMenuProps<TData> {
  /** How the trigger is drawn (`PanelTriggerAppearance`): in the control bar's look where the bar
   *  draws the menu, quiet. A menu outside any bar is given none and keeps `PanelTrigger`'s own
   *  look. */
  readonly appearance?: PanelTriggerAppearance;
  /** The table's leaf columns, in the order the menu lists them; the ones the reader may not
   *  hide are left out. */
  readonly columns: readonly Column<TData, unknown>[];
  readonly size?: ControlSize;
}

/**
 * The one columns menu: a trigger and the panel of tick boxes that says which of a table's
 * columns are shown. It is drawn in the page's control row (`ControlRow`), beside the View menu
 * and, on the project List, the Filters trigger, and keeps its own open state.
 */
export function ColumnsMenu<TData>({
  appearance,
  columns,
  size,
}: ColumnsMenuProps<TData>): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <PanelTrigger
      align="right"
      appearance={appearance}
      control={CONTROL.columnsMenu}
      label="Columns"
      onOpenChange={setOpen}
      open={open}
      size={size}
    >
      {() =>
        columns
          .filter((column) => column.getCanHide())
          .map((column) => (
            <div className="rounded-control px-2 py-1 hover:bg-surface-hover" key={column.id}>
              <Checkbox
                checked={column.getIsVisible()}
                label={String(column.columnDef.header)}
                onCheckedChange={(checked) => column.toggleVisibility(checked)}
              />
            </div>
          ))
      }
    </PanelTrigger>
  );
}
