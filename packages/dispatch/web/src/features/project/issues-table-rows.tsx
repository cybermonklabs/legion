import type { Row } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { ListGroupRow } from "../../components/list/ListFrame";
import { issueStatuses, statusLabel } from "../../lib/issue-status";
import { issueStatusScale } from "../../theme/classes";
import { surfaceMutedBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { columnFilterSpec, type Item } from "./issues-table-model";

export function GroupRow({
  row,
  grouping,
  columns,
  continued,
  index,
  measure,
  shown,
  viewportWidth,
}: {
  continued?: boolean;
  shown?: number;
  index: number;
  measure: (element: Element | null) => void;
  row: Row<Item>;
  grouping: string;
  columns: number;
  viewportWidth: number;
}): ReactNode {
  const leaves = row.getLeafRows().filter((leaf) => !leaf.getIsGrouped());
  const value = String(row.groupingValue ?? "");
  const groupedBy = columnFilterSpec(grouping);
  const heading = groupedBy?.kind === "picks" && groupedBy.show ? groupedBy.show(value) : value;
  const here = shown ?? leaves.length;
  const count =
    here === leaves.length
      ? `${leaves.length} ${leaves.length === 1 ? "issue" : "issues"}`
      : `${here} of ${leaves.length} issues`;
  const leafCounts = new Map<string, number>();
  let next = Number.POSITIVE_INFINITY;
  for (const leaf of leaves) {
    const { issue, queue } = leaf.original;
    leafCounts.set(issue.status, (leafCounts.get(issue.status) ?? 0) + 1);
    if (queue !== undefined && queue < next) next = queue;
  }
  const byStatus = issueStatuses
    .map((status) => [status, leafCounts.get(status) ?? 0] as const)
    .filter(([, count]) => count > 0);
  return (
    <ListGroupRow
      columns={columns}
      continued={continued === true}
      count={Number.isFinite(next) ? `${count} · next in queue #${next}` : count}
      expanded={row.getIsExpanded()}
      form="table"
      index={index}
      label={`${row.getIsExpanded() ? "Collapse" : "Expand"} ${heading}, ${count}${continued ? ", continued" : ""}`}
      measure={measure}
      onToggle={row.getToggleExpandedHandler()}
      title={heading}
      width={Math.max(180, viewportWidth - 20)}
    >
      <span className="flex items-center gap-2">
        <span
          aria-hidden
          className={`flex h-2 w-32 overflow-hidden rounded-full ${surfaceMutedBg}`}
        >
          {byStatus.map(([status, count]) => (
            <span className={issueStatusScale[status]} key={status} style={{ flex: count }} />
          ))}
        </span>
        <span className={`text-xs ${textMutedOnSurfaceMuted}`}>
          {byStatus
            .map(([status, count]) => `${count} ${statusLabel(status).toLowerCase()}`)
            .join(" · ")}
        </span>
      </span>
    </ListGroupRow>
  );
}
