import { useSortable } from "@dnd-kit/sortable";
import { type ComponentProps, useCallback } from "react";

import { IssueRow } from "../project/issues-table-rows";

export function RankedIssueRow(props: ComponentProps<typeof IssueRow>) {
  const { listeners, setNodeRef, transform, transition, isDragging } = useSortable({
    id: props.row.id,
  });
  const { measure } = props;
  const ref = useCallback(
    (node: Element | null) => {
      setNodeRef(node instanceof HTMLElement ? node : null);
      measure(node);
    },
    [measure, setNodeRef]
  );
  return (
    <IssueRow
      {...props}
      measure={ref}
      rowProps={{
        ...listeners,
        onDragStart: (event) => event.preventDefault(),
        style: {
          cursor: isDragging ? "grabbing" : "grab",
          transform: transform === null ? undefined : `translateY(${transform.y}px)`,
          transition,
        },
      }}
    />
  );
}
