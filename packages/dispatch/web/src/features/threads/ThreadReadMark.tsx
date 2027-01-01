import type { ReactNode } from "react";

import { EVENT_FRESH } from "../refs/reference-target";
import { useMarkThreadRead } from "./useMarkThreadRead";

export interface ThreadMark {
  readonly at: string;
  readonly issueKey: string;
  readonly threadId: string;
}

export function ThreadReadMark({ mark }: { mark: ThreadMark }): ReactNode {
  const { ref } = useMarkThreadRead({
    enabled: true,
    freshness: EVENT_FRESH,
    newestShownAt: mark.at,
    owner: { issue: mark.issueKey },
    threadId: mark.threadId,
  });
  return (
    <span
      aria-hidden="true"
      className="pointer-events-none absolute inset-x-0 bottom-0 h-px"
      data-thread-read={mark.threadId}
      ref={ref}
    />
  );
}
