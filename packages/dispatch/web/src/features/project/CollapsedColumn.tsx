import { useDroppable } from "@dnd-kit/core";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { type BoardReadScope, boardCountQuery } from "../../api/board-reads";
import { Pill } from "../../components/Pill";
import { selectedCardBorder, textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, focusVisibleRing, surfaceMutedBg } from "../../theme/shell-classes";
import {
  type BoardColumn,
  laneColumnId,
  laneKey,
  type PriorityLane,
  statusLabel,
} from "./board-model";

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
      className={`w-10 shrink-0 snap-start outline-none focus-visible:ring-2 ${focusVisibleRing}`}
      data-board-column={column.status}
      data-board-lane={lane === undefined ? undefined : laneKey(lane)}
      ref={setNodeRef}
      tabIndex={-1}
    >
      <div
        className={`flex h-full min-h-[52px] flex-col items-center gap-3 rounded-xl border px-1 py-3 ${isOver ? selectedCardBorder : borderDefault} ${surfaceMutedBg}`}
        data-testid="board-column-rail"
      >
        <Pill>{count?.total ?? "–"}</Pill>
        <span
          className={`text-sm font-semibold tracking-wide ${textPrimaryOnSurface}`}
          style={{ writingMode: "vertical-rl" }}
          {...{ elementtiming: count === undefined ? undefined : "board-empty" }}
        >
          {label}
        </span>
      </div>
    </section>
  );
}
