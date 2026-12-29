import { Checkbox } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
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
      {() => (
        <div className="flex flex-col px-2 xl:any-pointer-coarse:gap-4">
          {columns
            .filter((column) => column.getCanHide())
            .map((column) => (
              <Checkbox
                checked={column.getIsVisible()}
                key={column.id}
                label={String(column.columnDef.header)}
                onCheckedChange={(visible) => column.toggleVisibility(visible)}
              />
            ))}
        </div>
      )}
    </PanelTrigger>
  );
}
