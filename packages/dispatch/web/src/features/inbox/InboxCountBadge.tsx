import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

/** The Inbox's one number as a badge beside the word Inbox: the navigation's and the phone Inbox
 *  bar's, one colour for one meaning, since the count is what waits on the reader. Nothing at 0.
 *  Padded 4 px on every side, the design language's spacing step. */
export function InboxCountBadge({ count }: { count: number }): ReactNode {
  if (count === 0) return null;
  return (
    <span className={`rounded-full p-1 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}>
      {count}
    </span>
  );
}
