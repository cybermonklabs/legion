import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";

import { issueProject } from "../../lib/issue-key";
import { issueStatuses, statusLabel, statusText } from "../../lib/issue-status";
import {
  columnsById,
  phoneHidden,
  type TableColumn,
  tableLayout,
} from "../priorities/priority-table-model";
import {
  type IssueMilestones,
  READING,
  STATE_ORDER,
  stateFacets,
  stateHeading,
  summaryOf,
} from "./priority-issue-lines";

export interface PriorityIssueItem {
  readonly issue: IssueListItemV2;
  readonly place: number;
  readonly order: string;
  readonly project: string;
  readonly milestones: IssueMilestones;
}

export function buildPriorityIssueItems(
  issues: readonly IssueListItemV2[],
  milestones: ReadonlyMap<string, IssueMilestones>
): PriorityIssueItem[] {
  return issues.map((issue, index) => ({
    issue,
    milestones: milestones.get(issue.key) ?? READING,
    order: `#${index + 1}`,
    place: index + 1,
    project: issueProject(issue.key),
  }));
}

/** The keys in a new order after a move, or the same order where the move names no key of it. */
export function movedOrder(
  order: readonly string[],
  moved: string,
  onto: string
): readonly string[] {
  const from = order.indexOf(moved);
  const to = order.indexOf(onto);
  if (from === -1 || to === -1 || from === to) return order;
  const rest = order.filter((key) => key !== moved);
  return [...rest.slice(0, to), moved, ...rest.slice(to)];
}

function nextName(item: PriorityIssueItem): string {
  return item.milestones.kind === "read" ? (summaryOf(item.milestones.lines).next?.name ?? "") : "";
}

export function matchesPriorityIssueSearch(item: PriorityIssueItem, search: string): boolean {
  const words = search.trim().toLowerCase();
  if (words === "") return true;
  const names =
    item.milestones.kind === "read" ? item.milestones.lines.map((line) => line.name) : [];
  return [item.issue.key, item.issue.title, ...names].join(" ").toLowerCase().includes(words);
}

const statusOf = (item: PriorityIssueItem): string => statusText(item.issue.status);

export const PRIORITY_ISSUE_COLUMNS: readonly TableColumn<PriorityIssueItem>[] = [
  { id: "order", header: "#", size: 80, min: 80, pinned: true, text: (item) => item.order },
  {
    id: "title",
    header: "Priority issue",
    size: 380,
    min: 160,
    pinned: true,
    text: (item) => `${item.issue.key} ${item.issue.title}`,
  },
  {
    id: "state",
    header: "Milestones",
    size: 180,
    min: 136,
    wrap: true,
    values: (item) => stateFacets(item.milestones),
    group: (item) => stateHeading(item.milestones),
    order: STATE_ORDER,
  },
  {
    id: "next",
    header: "Next milestone, days",
    size: 210,
    min: 160,
    wrap: true,
    text: nextName,
  },
  {
    id: "status",
    header: "Status, work",
    size: 240,
    min: 120,
    wrap: true,
    values: (item) => [statusOf(item)],
    group: statusOf,
    order: issueStatuses.map((status) => statusLabel(status)),
  },
  {
    id: "project",
    header: "Project",
    size: 80,
    min: 72,
    values: (item) => [item.project],
    group: (item) => item.project,
  },
];

export const PRIORITY_ISSUE_COLUMNS_BY_ID = columnsById(PRIORITY_ISSUE_COLUMNS);

export const PRIORITY_ISSUE_ROW_ATTRIBUTE = "data-priority-issue-row";
export const PRIORITY_ISSUE_GROUP_ATTRIBUTE = "data-priority-issue-group";
export const PRIORITY_ISSUE_LINK_ATTRIBUTE = "data-priority-issue-link";

export const PRIORITY_ISSUE_LAYOUT = {
  ...tableLayout(PRIORITY_ISSUE_COLUMNS, "title", PRIORITY_ISSUE_ROW_ATTRIBUTE),
  fills: "title",
};
export const PRIORITY_ISSUE_PHONE_HIDDEN = phoneHidden(PRIORITY_ISSUE_COLUMNS);
export const PRIORITY_ISSUE_SORTING = [{ id: "order", desc: false }];
