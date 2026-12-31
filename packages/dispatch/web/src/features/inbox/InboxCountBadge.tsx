import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

export function InboxCountBadge({ count }: { count: number }): ReactNode {
  if (count === 0) return null;
  return (
    <span
      className={`inline-flex min-h-5 min-w-5 items-center justify-center rounded-full px-1 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
    >
      {count}
    </span>
  );
}
