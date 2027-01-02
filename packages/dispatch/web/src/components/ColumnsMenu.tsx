import { Button, Checkbox } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { CONTROL, type ControlSize } from "./control-names";
import {
  type BarAppearance,
  type PanelItemProps,
  PanelTrigger,
  type PanelTriggerFace,
} from "./PanelTrigger";

const LABEL = "Columns";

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
      // biome-ignore lint/plugin/free-element-prop: render the caller's column controls only when the panel opens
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

function SecondaryColumnsButton({ children: _children, ref, ...props }: PanelItemProps): ReactNode {
  return (
    <Button
      {...props}
      ref={(button) => {
        ref.current = button;
      }}
      variant="secondary"
    >
      {LABEL}
    </Button>
  );
}

const SECONDARY_COLUMNS = { Item: SecondaryColumnsButton, kind: "item" } as const;

export function ColumnsMenu<TData = unknown>({
  appearance,
  columns,
  onOpenChange,
  open,
  rows,
  size,
}: ColumnsMenuProps<TData>): ReactNode {
  const [localOpen, setLocalOpen] = useState(false);
  const face = (
    columns === undefined && appearance === undefined
      ? { appearance: SECONDARY_COLUMNS, label: LABEL }
      : { appearance, label: LABEL }
  ) satisfies PanelTriggerFace;
  return (
    <PanelTrigger
      align="right"
      {...face}
      control={CONTROL.columnsMenu}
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
