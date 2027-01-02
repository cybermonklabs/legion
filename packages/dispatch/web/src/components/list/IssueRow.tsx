import type { IssueSummary } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import type { Row } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { selectedCardBg } from "../../theme/classes";
import { listFocusRing } from "../../theme/shell-classes";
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
  starting,
}: {
  allIn: boolean;
  busy: boolean;
  index: number;
  measure: (element: Element | null) => void;
  moved: ReadonlySet<string>;
  onStartNext: ((key: string) => void) | undefined;
  row: Row<TItem>;
  starting?: string | null | undefined;
}): ReactNode {
  const { issue, queue } = row.original;
  const changed = moved.has(issue.key);
  return (
    <tr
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
      >
        {onStartNext === undefined ? undefined : allIn && queue !== undefined && queue > 1 ? (
          <span className="opacity-0 group-hover:opacity-100 focus-within:opacity-100 any-pointer-coarse:opacity-100">
            <Button
              onClick={heldPress(busy, () => onStartNext(issue.key)).onClick}
              pending={busy}
              variant="secondary-small"
            >
              {starting === issue.key ? "Starting next…" : "Start next"}
            </Button>
          </span>
        ) : null}
      </DataTableCells>
    </tr>
  );
}
