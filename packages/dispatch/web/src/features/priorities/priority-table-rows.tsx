import type { Row } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { DataTableCells, type LineProps } from "../../components/DataTable";
import { selectedCardBg } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";

export function TableBodyRow<Row_>({
  dragging,
  index,
  label,
  measure,
  onDrop,
  row,
}: LineProps & {
  dragging: string | undefined;
  label: string;
  onDrop: (onto: string) => void;
  row: Row<Row_>;
}): ReactNode {
  const dragged = dragging === row.id;
  return (
    <tr
      aria-label={label}
      className={`group align-top outline-none focus-visible:ring-2 ${focusVisibleRing} ${dragged ? selectedCardBg : ""}`}
      data-index={index}
      data-priority-group={row.getParentRow()?.id ?? "ungrouped"}
      data-priority-row={row.id}
      onDragOver={(event) => {
        if (dragging === undefined) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "move";
      }}
      onDrop={(event) => {
        if (dragging === undefined) return;
        event.preventDefault();
        if (dragging !== row.id) onDrop(row.id);
      }}
      ref={measure}
      tabIndex={-1}
    >
      <DataTableCells highlight={dragged ? selectedCardBg : undefined} row={row} />
    </tr>
  );
}
