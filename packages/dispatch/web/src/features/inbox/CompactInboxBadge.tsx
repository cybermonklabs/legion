import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { railHoverBg, railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";
import { useDrawnInboxCount } from "./useInboxCount";

export function CompactInboxBadge({ onInboxPage }: { onInboxPage: boolean }): ReactNode {
  const { count, pending } = useDrawnInboxCount();
  const counted = count !== undefined && count !== 0;
  const label = counted ? `Inbox ${count}` : "Inbox";
  const badge = {
    className: `whitespace-nowrap rounded-full px-2 py-1 text-xs font-semibold ${
      counted ? `${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}` : railHoverBg
    }`,
    "data-inbox-count-pending": pending || undefined,
  };
  return onInboxPage ? (
    <span {...badge}>{label}</span>
  ) : (
    <Link {...badge} to="/">
      {label}
    </Link>
  );
}
