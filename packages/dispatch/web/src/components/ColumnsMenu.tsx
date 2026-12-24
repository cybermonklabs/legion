import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { checkboxAccent, surfaceMutedHoverBg } from "../theme/classes";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

export interface ColumnsMenuProps<TData> {
  readonly appearance?: PanelTriggerAppearance;
  readonly columns: readonly Column<TData, unknown>[];
  readonly size?: ControlSize;
}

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
            <label
              className={`flex items-center gap-2 rounded px-2 py-1 ${surfaceMutedHoverBg}`}
              key={column.id}
            >
              <input
                checked={column.getIsVisible()}
                className={checkboxAccent}
                onChange={column.getToggleVisibilityHandler()}
                type="checkbox"
              />
              {String(column.columnDef.header)}
            </label>
          ))
      }
    </PanelTrigger>
  );
}
