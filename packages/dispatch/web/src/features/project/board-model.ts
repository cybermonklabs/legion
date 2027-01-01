import type { IssueStatus } from "@legion/contracts";
import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";
import type { IssuePriority, IssueSummary, UpdateIssueInput } from "../../api/types";
import { issuePriority } from "../issue/issue-priority";

export const issueStatuses = ISSUE_STATUSES;
export type { IssueStatus };
export const openIssueStatuses = issueStatuses.filter((status) => status !== "done");

const statusLabels: Record<IssueStatus, string> = {
  triage: "Triage",
  icebox: "Icebox",
  backlog: "Backlog",
  todo: "Todo",
  in_progress: "In progress",
  testing: "Testing",
  needs_review: "Needs review",
  retro: "Retro",
  done: "Done",
};

export function isIssueStatus(value: string): value is IssueStatus {
  return (issueStatuses as readonly string[]).includes(value);
}

export function statusRank(status: string): number {
  return isIssueStatus(status) ? issueStatuses.indexOf(status) : issueStatuses.length;
}

export function statusLabel(status: IssueStatus): string {
  return statusLabels[status];
}

export function statusText(status: string): string {
  return isIssueStatus(status) ? statusLabel(status) : status;
}

export interface BoardColumn {
  readonly status: IssueStatus;
  readonly issues: IssueSummary[];
  readonly total?: number;
}

export function groupIssuesByStatus(issues: readonly IssueSummary[]): BoardColumn[] {
  return issueStatuses.map((status) => ({
    status,
    issues: issues.filter((issue) => issue.status === status),
  }));
}

export function rankInputForInsertion(
  issues: readonly IssueSummary[],
  insertionIndex: number
): { before?: string; after?: string } {
  const before = issues[insertionIndex];
  const after = issues[insertionIndex - 1];
  return {
    ...(after === undefined ? {} : { after: after.key }),
    ...(before === undefined ? {} : { before: before.key }),
  };
}

export interface DropTarget {
  readonly status: IssueStatus;
  readonly insertionIndex: number;
}

function resolveDropTarget<Cell>(
  issues: readonly IssueSummary[],
  activeKey: string,
  overId: string,
  cellOf: (issue: IssueSummary) => Cell,
  cellId: (cell: Cell) => string,
  parseCellId: (id: string) => Cell | undefined
): { cell: Cell; insertionIndex: number } | undefined {
  if (activeKey === overId) {
    return undefined;
  }
  if (!issues.some((issue) => issue.key === activeKey)) {
    return undefined;
  }
  const overIssue = issues.find((issue) => issue.key === overId);
  if (overIssue !== undefined) {
    const cell = cellOf(overIssue);
    const id = cellId(cell);
    const cellIssues = issues.filter((issue) => cellId(cellOf(issue)) === id);
    return { cell, insertionIndex: cellIssues.findIndex((issue) => issue.key === overId) };
  }
  const cell = parseCellId(overId);
  if (cell === undefined) {
    return undefined;
  }
  const id = cellId(cell);
  return {
    cell,
    insertionIndex: issues.filter(
      (issue) => cellId(cellOf(issue)) === id && issue.key !== activeKey
    ).length,
  };
}

export function dropTarget(
  issues: readonly IssueSummary[],
  activeKey: string,
  overId: string
): DropTarget | undefined {
  const resolved = resolveDropTarget<IssueStatus>(
    issues,
    activeKey,
    overId,
    (issue) => issue.status as IssueStatus,
    (status) => status,
    (id) => {
      const status = id.replace(/^status:/, "");
      return isIssueStatus(status) ? status : undefined;
    }
  );
  return resolved === undefined
    ? undefined
    : { status: resolved.cell, insertionIndex: resolved.insertionIndex };
}

function placeInColumn(
  issues: readonly IssueSummary[],
  active: IssueSummary,
  targetStatus: IssueStatus,
  insertionIndex: number,
  cellPredicate: (issue: IssueSummary) => boolean,
  applyTarget: (issue: IssueSummary) => IssueSummary,
  isNoOp: (active: IssueSummary) => boolean,
  isVisible: (issue: IssueSummary) => boolean
): { issues: IssueSummary[]; rank: { before?: string; after?: string } } | undefined {
  const columns = groupIssuesByStatus(issues.filter((issue) => issue.key !== active.key));
  const target = columns.find((column) => column.status === targetStatus);
  if (target === undefined) {
    return undefined;
  }
  const cell = target.issues.filter((issue) => cellPredicate(issue) && isVisible(issue));
  const index = Math.min(Math.max(insertionIndex, 0), cell.length);
  const rank = rankInputForInsertion(cell, index);
  const below = cell[index];
  const above = cell[index - 1];
  const spliceAt =
    below !== undefined
      ? target.issues.findIndex((issue) => issue.key === below.key)
      : above !== undefined
        ? target.issues.findIndex((issue) => issue.key === above.key) + 1
        : target.issues.length;
  target.issues.splice(spliceAt, 0, applyTarget(active));
  const moved = columns.flatMap((column) => column.issues);
  if (isNoOp(active) && moved.every((issue, position) => issue.key === issues[position]?.key)) {
    return undefined;
  }
  return { issues: moved, rank };
}

export function moveIssue(
  issues: readonly IssueSummary[],
  key: string,
  targetStatus: IssueStatus,
  insertionIndex: number,
  isVisible: (issue: IssueSummary) => boolean = () => true
): { issues: IssueSummary[]; input: UpdateIssueInput } | undefined {
  const active = issues.find((issue) => issue.key === key);
  if (active === undefined) {
    return undefined;
  }
  const placed = placeInColumn(
    issues,
    active,
    targetStatus,
    insertionIndex,
    () => true,
    (issue) => ({ ...issue, status: targetStatus }),
    (candidate) => candidate.status === targetStatus,
    isVisible
  );
  if (placed === undefined) {
    return undefined;
  }
  return {
    issues: placed.issues,
    input: {
      ...(active.status === targetStatus ? {} : { status: targetStatus }),
      rank: placed.rank,
    },
  };
}

export type PriorityLane = IssuePriority | null;

export const priorityLanes: readonly PriorityLane[] = [0, 1, 2, 3, null];

export function laneLabel(lane: PriorityLane): string {
  return lane === null ? "No priority" : `P${lane}`;
}

export function laneKey(lane: PriorityLane): string {
  return lane === null ? "none" : String(lane);
}

export function laneFromKey(value: string): PriorityLane | undefined {
  if (value === "none") {
    return null;
  }
  return /^[0-3]$/.test(value) ? (Number(value) as IssuePriority) : undefined;
}

export interface BoardLane {
  readonly lane: PriorityLane;
  readonly columns: BoardColumn[];
}

export function groupIssuesByLane(issues: readonly IssueSummary[]): BoardLane[] {
  const cells: Record<string, IssueSummary[]> = {};
  for (const issue of issues) {
    const key = `${laneKey(issuePriority(issue).level)}|${issue.status}`;
    const bucket = cells[key];
    if (bucket === undefined) {
      cells[key] = [issue];
    } else {
      bucket.push(issue);
    }
  }
  return priorityLanes.map((lane) => ({
    lane,
    columns: issueStatuses.map((status) => ({
      status,
      issues: cells[`${laneKey(lane)}|${status}`] ?? [],
    })),
  }));
}

export function laneColumnId(status: IssueStatus, lane: PriorityLane): string {
  return `lane:${laneKey(lane)}|status:${status}`;
}

function parseLaneColumnId(id: string): { status: IssueStatus; lane: PriorityLane } | undefined {
  const match = /^lane:([^|]+)\|status:(.+)$/.exec(id);
  if (match === null) {
    return undefined;
  }
  const [, lanePart, statusPart] = match;
  const lane = lanePart === undefined ? undefined : laneFromKey(lanePart);
  if (lane === undefined || statusPart === undefined || !isIssueStatus(statusPart)) {
    return undefined;
  }
  return { status: statusPart, lane };
}

export interface LaneDropTarget {
  readonly status: IssueStatus;
  readonly lane: PriorityLane;
  readonly insertionIndex: number;
}

export function laneDropTarget(
  issues: readonly IssueSummary[],
  activeKey: string,
  overId: string
): LaneDropTarget | undefined {
  const resolved = resolveDropTarget<{ status: IssueStatus; lane: PriorityLane }>(
    issues,
    activeKey,
    overId,
    (issue) => ({ status: issue.status as IssueStatus, lane: issuePriority(issue).level }),
    (cell) => laneColumnId(cell.status, cell.lane),
    parseLaneColumnId
  );
  return resolved === undefined
    ? undefined
    : {
        status: resolved.cell.status,
        lane: resolved.cell.lane,
        insertionIndex: resolved.insertionIndex,
      };
}

export function moveIssueToLane(
  issues: readonly IssueSummary[],
  key: string,
  targetStatus: IssueStatus,
  targetLane: PriorityLane,
  insertionIndex: number,
  isVisible: (issue: IssueSummary) => boolean = () => true
): { issues: IssueSummary[]; input: UpdateIssueInput } | undefined {
  const active = issues.find((issue) => issue.key === key);
  if (active === undefined) {
    return undefined;
  }
  const { level, own } = issuePriority(active);
  if (targetLane === null && own === null && level !== null) {
    return undefined;
  }
  const inLane = (issue: IssueSummary) => issuePriority(issue).level === targetLane;
  const relaned = level !== targetLane;
  const placed = placeInColumn(
    issues,
    active,
    targetStatus,
    insertionIndex,
    inLane,
    (issue) => {
      if (!relaned) return { ...issue, status: targetStatus };
      if (targetLane === null && issue.parent !== null) {
        return { ...issue, status: targetStatus, priority: null };
      }
      return {
        ...issue,
        status: targetStatus,
        priority: targetLane,
        priority_from: null,
        resolved_priority: targetLane,
      };
    },
    (candidate) => candidate.status === targetStatus && inLane(candidate),
    isVisible
  );
  if (placed === undefined) {
    return undefined;
  }
  return {
    issues: placed.issues,
    input: {
      ...(active.status === targetStatus ? {} : { status: targetStatus }),
      ...(relaned ? { priority: targetLane } : {}),
      rank: placed.rank,
    },
  };
}
