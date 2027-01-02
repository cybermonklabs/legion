import type { Row } from "@tanstack/react-table";
import type { ReactNode } from "react";

import { DataTableRow, type LineProps } from "../../components/DataTable";
import type { PriorityIssueItem } from "./priority-issues-model";

export function PriorityIssueRow({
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
  row: Row<PriorityIssueItem>;
}): ReactNode {
  return (
    <DataTableRow
      aria-label={label}
      chosen={dragging === row.id}
      data-priority-issue-group={row.getParentRow()?.id ?? "ungrouped"}
      data-priority-issue-row={row.id}
      index={index}
      measure={measure}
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
      row={row}
    />
  );
}
