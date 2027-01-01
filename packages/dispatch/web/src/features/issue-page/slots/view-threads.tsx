import { type ReactNode, useEffect } from "react";

import ThreadsTab from "../../issue-threads/ThreadsTab";
import type { ViewSlotProps } from "./stage";

export function ViewThreadsSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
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
