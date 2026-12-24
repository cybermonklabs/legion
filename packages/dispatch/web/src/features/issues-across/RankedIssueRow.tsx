import { useSortable } from "@dnd-kit/sortable";
import { type ComponentProps, useCallback } from "react";

import { IssueRow } from "../../components/list/IssueRow";
import type { Item } from "../project/issues-table-model";

export function RankedIssueRow(props: ComponentProps<typeof IssueRow<Item>>) {
  const { id } = props.row;
  const { listeners, setNodeRef, transform, transition } = useSortable({ id });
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
        style: {
          cursor: "grab",
          transform: transform === null ? undefined : `translateY(${transform.y}px)`,
          transition,
        },
      }}
    />
  );
}
