import { useSortable } from "@dnd-kit/sortable";
import { type ComponentProps, type ReactNode, useCallback } from "react";
import { IssueRow } from "../../components/list/IssueRow";
import type { Item } from "../project/issues-table-model";

export function RankedIssueRow(props: ComponentProps<typeof IssueRow<Item>>): ReactNode {
  const { attributes, isDragging, listeners, setNodeRef, transform, transition } = useSortable({
    id: props.row.original.issue.key,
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
        "aria-describedby": attributes["aria-describedby"],
        onMouseDown: (event) => {
          if (!(event.target instanceof Element) || !event.target.closest("a,button")) {
            listeners?.onMouseDown?.(event);
          }
        },
        onTouchStart: (event) => {
          if (!(event.target instanceof Element) || !event.target.closest("a,button")) {
            listeners?.onTouchStart?.(event);
          }
        },
        onDragStart: (event) => event.preventDefault(),
        style: {
          cursor: isDragging ? "grabbing" : "grab",
          position: "relative",
          transform: transform === null ? undefined : `translateY(${transform.y}px)`,
          transition,
          zIndex: isDragging ? 20 : undefined,
        },
      }}
    />
  );
}
