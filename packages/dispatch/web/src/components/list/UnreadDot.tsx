import type { ReactNode } from "react";
import { badgeBlocking } from "../../theme/shell-classes";
import type { IssueSummary } from "../../api/types";

export function issueIsUnread(issue: IssueSummary, lastReadSequence: number): boolean {
  return issue.last_seq > lastReadSequence;
}

export function UnreadDot(): ReactNode {
  return <span aria-hidden className={`size-2 rounded-full ${badgeBlocking.bg}`} title="Unread" />;
}
