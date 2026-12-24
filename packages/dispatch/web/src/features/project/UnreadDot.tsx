import type { ReactNode } from "react";

import type { IssueSummary } from "../../api/types";
import { badgeBlocking } from "../../theme/shell-classes";

export function issueIsUnread(issue: IssueSummary, lastReadSequence: number): boolean {
  return issue.last_seq > lastReadSequence;
}

export function UnreadDot(): ReactNode {
  return <span aria-hidden className={`size-2 rounded-full ${badgeBlocking.bg}`} title="Unread" />;
}
