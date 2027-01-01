import type { Row } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { DataTableCells, type LineProps } from "../../components/DataTable";
import { listRowClass } from "../../components/list/row-class";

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
      className={`align-top ${listRowClass(dragged)}`}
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
      <DataTableCells chosen={dragged} row={row} />
    </tr>
  );
}
