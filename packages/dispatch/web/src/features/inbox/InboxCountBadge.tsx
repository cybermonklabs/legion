import type { ReactNode } from "react";

import { pillCompactShapeClassName } from "../../components/Pill";
import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

/** The Inbox's one number as a badge beside the word Inbox: the navigation's and the phone Inbox
 *  bar's, one colour for one meaning, since the count is what waits on the reader. Nothing at 0. */
export function InboxCountBadge({ count }: { count: number }): ReactNode {
  if (count === 0) return null;
  return (
    <span
      className={`${pillCompactShapeClassName} ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
    >
      {count}
    </span>
  );
}
