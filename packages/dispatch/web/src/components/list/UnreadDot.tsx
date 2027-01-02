import type { IssueSummary } from "@legion/contracts";
import { ChipText } from "@legion/design/ui";
import type { ReactNode } from "react";
import { unreadDotBg } from "../../theme/classes";

export function issueIsUnread(issue: IssueSummary, lastReadSequence: number): boolean {
  return issue.last_seq > lastReadSequence;
}

export function UnreadLabel(): ReactNode {
  return (
    <span className="-my-1 inline-flex shrink-0 self-center">
      <ChipText label="New" tone="info" />
    </span>
  );
}

export function UnreadDot({ title }: { readonly title?: string }): ReactNode {
  return (
    <span
      aria-label="Unread"
      className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
      role="img"
      title={title}
    />
  );
}
