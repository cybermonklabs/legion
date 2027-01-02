import { type IssueStatus, issueStatuses, statusLabel } from "../../lib/issue-status";
import type { BoardColumn } from "./board-model";

export interface BoardFocus {
  readonly status: IssueStatus;
  readonly index: number | null;
}

export type RoveKey = "j" | "k" | "h" | "l";
export type MoveDirection = "down" | "up" | "prev" | "next";

function landIn(
  columns: readonly BoardColumn[],
  isCollapsed: (status: IssueStatus) => boolean,
  status: IssueStatus,
  index: number | null
): BoardFocus {
  const count = columns.find((column) => column.status === status)?.issues.length ?? 0;
  if (count === 0 || isCollapsed(status)) {
    return { status, index: null };
  }
  return { status, index: Math.min(Math.max(index ?? 0, 0), count - 1) };
}

export function focusTarget(
  columns: readonly BoardColumn[],
  isCollapsed: (status: IssueStatus) => boolean,
  current: BoardFocus | null,
  key: RoveKey
): BoardFocus {
  const first = key === "j" || key === "l";
  if (current === null) {
    const ordered = first ? columns : [...columns].reverse();
    const column = ordered.find((entry) => entry.issues.length > 0 && !isCollapsed(entry.status));
    if (column !== undefined) {
      return { status: column.status, index: first ? 0 : column.issues.length - 1 };
    }
    const edge = ordered[0];
    return edge === undefined
      ? { status: "triage", index: null }
      : { status: edge.status, index: null };
  }
  const position = issueStatuses.indexOf(current.status);
  switch (key) {
    case "j":
    case "k": {
      if (current.index === null) {
        return current;
      }
      return landIn(columns, isCollapsed, current.status, current.index + (key === "j" ? 1 : -1));
    }
    case "h":
    case "l": {
      const adjacent = issueStatuses[position + (key === "l" ? 1 : -1)];
      return adjacent === undefined
        ? current
        : landIn(columns, isCollapsed, adjacent, current.index);
    }
  }
}

export function keyboardMove(
  columns: readonly BoardColumn[],
  key: string,
  direction: MoveDirection
): { status: IssueStatus; insertionIndex: number } | undefined {
  const column = columns.find((entry) => entry.issues.some((issue) => issue.key === key));
  if (column === undefined) {
    return undefined;
  }
  const index = column.issues.findIndex((issue) => issue.key === key);
  switch (direction) {
    case "down":
      return index === column.issues.length - 1
        ? undefined
        : { status: column.status, insertionIndex: index + 1 };
    case "up":
      return index === 0 ? undefined : { status: column.status, insertionIndex: index - 1 };
    case "prev":
    case "next": {
      const status =
        issueStatuses[issueStatuses.indexOf(column.status) + (direction === "next" ? 1 : -1)];
      return status === undefined ? undefined : { status, insertionIndex: 0 };
    }
  }
}

export function announceMove(
  key: string,
  status: IssueStatus,
  position: number,
  count: number
): string {
  return status === "done"
    ? `${key} → ${statusLabel(status)}, closed`
    : `${key} → ${statusLabel(status)}, position ${position} of ${count}`;
}
