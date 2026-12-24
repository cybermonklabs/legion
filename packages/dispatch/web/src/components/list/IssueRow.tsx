import type { Row } from "@tanstack/react-table";
import type { ComponentPropsWithoutRef, ReactNode } from "react";

import type { IssueSummary } from "../../api/types";
import { selectedCardBg } from "../../theme/classes";
import { borderDefault, listFocusRing, surfaceBg } from "../../theme/shell-classes";
import { DataTableCells } from "../DataTable";
import { heldPress } from "../held-press";

/** What an issue's row reads of its table's item: the issue, and its place in Legion's queue
 *  where it has one, which offers its Start next. */
export interface IssueRowItem {
  readonly issue: IssueSummary;
  readonly queue?: number;
}

/** One issue's row: its cells, and the Start next the reader reaches by hovering it, which is
 *  held while a table action is out (`busy`, `heldPress`) as a `StepButton` is, and for the same
 *  reason: from its own press until the list read again moves its issue up the queue and takes
 *  it away, so it keeps the focus while its write is out and its going is the press's doing. A
 *  row draws Start next only behind the head of Legion's queue, and waits for every issue of the
 *  listing (`allIn`). A table's item carries more than `IssueRowItem` (the issue table's `Item`),
 *  and TanStack's `Row` is invariant in its item, so the row takes any item that holds the two. */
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
  /** Whether every issue of the listing is in, which Start next waits for (the issue table's
   *  `AllInContext`). */
  allIn: boolean;
  busy: boolean;
  index: number;
  measure: (element: Element | null) => void;
  /** The issues this action has just changed, which the row shows until the next one. */
  moved: ReadonlySet<string>;
  /** Starts the row's issue next: absent on a table that draws no row's actions - its listing
   *  holds no issue in Legion's queue (`listsQueued`), or its layout leaves them out
   *  (`rowActions`, `IssuesTable`) - which draws no cell for it. */
  onStartNext: ((key: string) => void) | undefined;
  row: Row<TItem>;
  rowProps?: Pick<ComponentPropsWithoutRef<"tr">, "onMouseDown" | "onTouchStart" | "style">;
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
      {...rowProps}
    >
      <DataTableCells
        cellClass={(cell) => (row.depth > 0 && cell.column.id === "select" ? "pl-6" : "")}
        highlight={changed ? selectedCardBg : undefined}
        row={row}
        // A table that offers no Start next (`onStartNext`) draws no cell after its columns.
        trailing={
          onStartNext === undefined ? undefined : allIn && queue !== undefined && queue > 1 ? (
            <button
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
