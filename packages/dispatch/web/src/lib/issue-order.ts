import type { IssueSummary } from "@legion/contracts";

import { issueStatuses } from "./issue-status";
import { compareTimestamps } from "./timestamps";

const statusPlaces = new Map<string, number>(issueStatuses.map((status, place) => [status, place]));

const inByteOrder = (left: string, right: string): number =>
  left === right ? 0 : left < right ? -1 : 1;

export function inIssueListOrder(left: IssueSummary, right: IssueSummary): number {
  return (
    (statusPlaces.get(left.status) ?? issueStatuses.length) -
      (statusPlaces.get(right.status) ?? issueStatuses.length) ||
    inByteOrder(left.rank, right.rank) ||
    compareTimestamps(left.created_at, right.created_at) ||
    inByteOrder(left.key, right.key)
  );
}

export const isQueued = ({ labels, status }: Pick<IssueSummary, "labels" | "status">): boolean =>
  status === "todo" && (labels ?? []).some((label) => label.toLowerCase() === "legion");
