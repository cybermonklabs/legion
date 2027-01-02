import { Checkbox } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { CONTROL, type ControlSize } from "./control-names";
import { type BarAppearance, PanelTrigger } from "./PanelTrigger";

export type ColumnsMenuProps<TData = unknown> = {
  readonly appearance?: BarAppearance;
  readonly onOpenChange?: (open: boolean) => void;
  readonly open?: boolean;
  readonly size?: ControlSize;
} & (
  | {
      readonly columns: readonly Column<TData, unknown>[];
      readonly rows?: undefined;
    }
  | {
      readonly columns?: undefined;
      readonly rows: () => ReactNode;
    }
);

function hideableColumnRows<TData>(columns: readonly Column<TData, unknown>[]): ReactNode {
  return (
    <div className="flex flex-col px-2">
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
  );
}

export function ColumnsMenu<TData = unknown>({
  appearance,
  columns,
  onOpenChange,
  open,
  rows,
  size,
}: ColumnsMenuProps<TData>): ReactNode {
  const [localOpen, setLocalOpen] = useState(false);
  return (
    <PanelTrigger
      align="right"
      appearance={appearance}
      control={CONTROL.columnsMenu}
      label="Columns"
      onOpenChange={(nextOpen) => {
        if (open === undefined) setLocalOpen(nextOpen);
        onOpenChange?.(nextOpen);
      }}
      open={open ?? localOpen}
      size={size}
    >
      {columns === undefined ? rows : () => hideableColumnRows(columns)}
    </PanelTrigger>
  );
}
