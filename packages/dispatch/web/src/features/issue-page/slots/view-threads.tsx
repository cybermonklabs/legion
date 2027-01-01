import { type ReactNode, useEffect } from "react";

import ThreadsTab from "../../issue-threads/ThreadsTab";
import type { ViewSlotProps } from "./stage";

export function ViewThreadsSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  // Below 768 px the column's inset is 12 px (`PAGE_INSET`); the 8 px here make it main's 20 px
  // phone gutter, which the reading strip of an open thread cancels (`PhoneReadingView`'s -mx-5).
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col max-md:px-2">
      <ThreadsTab
        issueKey={issue.key}
        priorities={{
          priority: issue.priority,
          priority_from: issue.priority_from ?? null,
          resolved_priority: issue.resolved_priority ?? null,
        }}
        record={route.kind === "threads" ? route.record : undefined}
        title={issue.title}
      />
    </div>
  );
}
