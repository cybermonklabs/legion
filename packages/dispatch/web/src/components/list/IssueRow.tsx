import type { Row } from "@tanstack/react-table";
import type { ComponentPropsWithoutRef, ReactNode } from "react";

import type { IssueSummary } from "../../api/types";
import { selectedCardBg } from "../../theme/classes";
import { borderDefault, listFocusRing, surfaceBg } from "../../theme/shell-classes";
import { DataTableCells } from "../DataTable";
import { heldPress } from "../held-press";

export interface IssueRowItem {
  readonly issue: IssueSummary;
  readonly queue?: number;
}

export function IssueRow<TItem extends IssueRowItem>({
  allIn,
  busy,
  index,
  measure,
  moved,
  onStartNext,
  row,
  rowProps,
}: {
  allIn: boolean;
  busy: boolean;
  index: number;
  measure: (element: Element | null) => void;
  moved: ReadonlySet<string>;
  onStartNext: ((key: string) => void) | undefined;
  row: Row<TItem>;
  rowProps?: Pick<
    ComponentPropsWithoutRef<"tr">,
    "onDragStart" | "onMouseDown" | "onTouchStart" | "style"
  >;
}): ReactNode {
  const { issue, queue } = row.original;
  const changed = moved.has(issue.key);
  return (
    <tr
      {...rowProps}
      aria-label={`${issue.key} ${issue.title}`}
      className={`group align-top ${listFocusRing} ${changed ? selectedCardBg : ""}`}
      data-index={index}
      data-issue-group={row.getParentRow()?.id ?? "ungrouped"}
      data-issue-row={issue.key}
      data-list-part="issue-row"
      data-moved={changed || undefined}
      ref={measure}
      tabIndex={-1}
    >
      <DataTableCells
        cellClass={(cell) => (row.depth > 0 && cell.column.id === "select" ? "pl-6" : "")}
        highlight={changed ? selectedCardBg : undefined}
        row={row}
        trailing={
          onStartNext === undefined ? undefined : allIn && queue !== undefined && queue > 1 ? (
            // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
            <button
              // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
              className={`rounded-md border px-2 py-0.5 text-xs whitespace-nowrap opacity-0 group-hover:opacity-100 focus:opacity-100 ${borderDefault} ${surfaceBg}`}
              {...heldPress(busy, () => onStartNext(issue.key))}
              type="button"
            >
              Start next
            </button>
          ) : null
        }
      />
    </tr>
  );
}
