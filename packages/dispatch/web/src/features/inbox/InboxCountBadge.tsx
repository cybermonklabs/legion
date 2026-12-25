import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

export function InboxCountBadge({
  count,
  onScale = false,
}: {
  count: number;
  onScale?: boolean;
}): ReactNode {
  if (count === 0) return null;
  return (
    <span
      className={`rounded-full text-xs ${onScale ? "p-1" : "px-1.5 py-0.5"} ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
    >
      {count}
    </span>
  );
}
