import type { IssueSummary } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import type { Row } from "@tanstack/react-table";
import type { ComponentPropsWithoutRef, ReactNode } from "react";
import { DataTableRow } from "../DataTable";
import { heldPress } from "../held-press";

export interface IssueRowItem {
  readonly issue: IssueSummary;
}

export interface IssueRowProps<TItem extends IssueRowItem> {
  readonly children?: ReactNode;
  readonly index: number;
  readonly measure: (element: Element | null) => void;
  readonly moved?: ReadonlySet<string>;
  readonly row: Row<TItem>;
  readonly rowProps?: Omit<
    ComponentPropsWithoutRef<"tr">,
    "aria-label" | "children" | "className" | "tabIndex"
  >;
}

export function StartNextAction({
  busy,
  onPress,
}: {
  busy: boolean;
  onPress: () => void;
}): ReactNode {
  return (
    <span className="opacity-0 group-hover:opacity-100 focus-within:opacity-100 any-pointer-coarse:opacity-100">
      <Button onClick={heldPress(busy, onPress).onClick} pending={busy} variant="secondary-small">
        Start next
      </Button>
    </span>
  );
}

export function IssueRow<TItem extends IssueRowItem>({
  children,
  index,
  measure,
  moved,
  row,
  rowProps,
}: IssueRowProps<TItem>): ReactNode {
  const { issue } = row.original;
  const changed = moved?.has(issue.key) === true;
  return (
    <DataTableRow
      {...rowProps}
      aria-label={`${issue.key} ${issue.title}`}
      cellClass={(cell) => (row.depth > 0 && cell.column.id === "select" ? "pl-6" : "")}
      chosen={changed}
      data-issue-group={row.getParentRow()?.id ?? "ungrouped"}
      data-issue-row={issue.key}
      data-list-part="issue-row"
      data-moved={changed || undefined}
      index={index}
      measure={measure}
      row={row}
    >
      {children}
    </DataTableRow>
  );
}
