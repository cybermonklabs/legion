import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { checkboxAccent, surfaceMutedHoverBg } from "../theme/classes";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

export type ColumnsMenuProps<TData = unknown> = {
  /** How the trigger is drawn (`PanelTriggerAppearance`): in the control bar's look where the bar
   *  draws the menu, quiet. A menu outside any bar is given none and keeps `PanelTrigger`'s own
   *  look. */
  readonly appearance?: PanelTriggerAppearance;
  readonly size?: ControlSize;
} & (
  | {
      /** The table's leaf columns, in the order the menu lists them; the ones the reader may not
       *  hide are left out. */
      readonly columns: readonly Column<TData, unknown>[];
      readonly rows?: undefined;
    }
  | {
      readonly columns?: undefined;
      /** The panel's rows, drawn by the table: a Markdown table's width controls
       *  (`ColumnWidthRows`, `column-width-rows.tsx`), which load with its controls. */
      readonly rows: () => ReactNode;
    }
);
/** The tick box of each of `columns` the reader may hide, which says whether it is shown. */
function hideableColumnRows<TData>(columns: readonly Column<TData, unknown>[]): () => ReactNode {
  return () =>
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
      ));
}

/**
 * The one columns menu: a trigger and its panel, of tick boxes that say which of a data table's
 * columns are shown, or of the rows a table draws itself (`rows`). It is drawn in a table's
 * control row (`ControlRow`) or its line, and keeps its own open state.
 */
export function ColumnsMenu<TData = unknown>(props: ColumnsMenuProps<TData>): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <PanelTrigger
      align="right"
      appearance={props.appearance}
      control={CONTROL.columnsMenu}
      label="Columns"
      onOpenChange={setOpen}
      open={open}
      size={props.size}
    >
      {props.columns === undefined ? props.rows : hideableColumnRows(props.columns)}
    </PanelTrigger>
  );
}
