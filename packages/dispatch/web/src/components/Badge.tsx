import type { ReactNode } from "react";

import { badgeBlocking } from "../theme/shell-classes";

export function AttentionBadge({ count }: { count: number }): ReactNode {
  return (
    <span
      className={`inline-flex min-h-5 min-w-5 shrink-0 items-center justify-center rounded-md px-1 text-xs font-semibold ${badgeBlocking.bg} ${badgeBlocking.text}`}
    >
      {count}
    </span>
  );
}
