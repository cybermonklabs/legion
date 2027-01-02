import { useDroppable } from "@dnd-kit/core";
import { ChipText } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { type BoardReadScope, boardCountQuery } from "../../api/board-reads";
import { StatusRail } from "../../components/list/status";
import { statusLabel } from "../../lib/issue-status";
import { selectedCardBorder } from "../../theme/classes";
import { borderDefault, listFocusRing, surfaceMutedBg } from "../../theme/shell-classes";
import { type BoardColumn, laneColumnId, laneKey, type PriorityLane } from "./board-model";

export function CollapsedColumn({
  column,
  lane,
  scope,
}: {
  column: BoardColumn;
  lane?: PriorityLane;
  scope: BoardReadScope;
}): ReactNode {
  const { isOver, setNodeRef } = useDroppable({
    id: lane === undefined ? `status:${column.status}` : laneColumnId(column.status, lane),
  });
  const label = statusLabel(column.status);
  const { data: count } = useQuery(
    boardCountQuery(scope.project, scope.filters, {
      status: column.status,
      ...(lane === undefined ? {} : { lane }),
    })
  );

  return (
    <section
      aria-label={`${label} (collapsed)`}
      className={`w-10 shrink-0 snap-start ${listFocusRing}`}
      data-board-column={column.status}
      data-board-lane={lane === undefined ? undefined : laneKey(lane)}
      ref={setNodeRef}
      tabIndex={-1}
    >
      <div
        className={`flex h-full min-h-[52px] flex-col items-center gap-3 rounded-lg border px-1 py-3 ${isOver ? selectedCardBorder : borderDefault} ${surfaceMutedBg}`}
        data-testid="board-column-rail"
      >
        <span className="flex w-max">
          <ChipText
            label={String(count?.total ?? "–")}
            tight={count !== undefined && count.total > 999}
            tone="label"
          />
        </span>
        <StatusRail
          elementTiming={count === undefined ? undefined : "board-empty"}
          status={column.status}
        />
      </div>
    </section>
  );
}
