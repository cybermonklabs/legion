import { Tooltip } from "@legion/design";
import { badgeBlocking } from "@legion/design/theme/shell-classes";
import { type ReactNode, useCallback, useState } from "react";
import type { IssueSummary } from "../../api/types";

export function issueIsUnread(issue: IssueSummary, lastReadSequence: number): boolean {
  return issue.last_seq > lastReadSequence;
}

/** The "events newer than your last read" marker a project list row and a board card share. */
export function UnreadDot(): ReactNode {
  const [owner, setOwner] = useState<HTMLElement | null>(null);
  const attach = useCallback((trigger: HTMLSpanElement | null) => {
    setOwner(trigger?.closest<HTMLElement>("[data-issue-row], [data-board-card]") ?? null);
  }, []);
  return (
    <Tooltip content="Unread" keyboardOwner={owner}>
      <span
        aria-hidden
        className={`size-2 rounded-full ${badgeBlocking.bg}`}
        data-unread-dot=""
        ref={attach}
      />
    </Tooltip>
  );
}
