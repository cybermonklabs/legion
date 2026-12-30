import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

export function InboxCountBadge({ count }: { count: number }): ReactNode {
  if (count === 0) return null;
  return (
    <span
      className={`rounded-full px-1.5 py-0.5 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
      data-inbox-count-on-scale=""
    >
      {count}
    </span>
  );
}
