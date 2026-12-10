import type { ReactNode } from "react";

import { useKept } from "../../components/kept";
import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

/** The Inbox's one number as a badge beside the word Inbox: the navigation's and the phone Inbox
 *  bar's, one colour for one meaning, since the count is what waits on the reader. Nothing at 0.
 *  Once drawn, the badge stays mounted and is hidden at 0 (`components/kept.tsx`): a thread's read
 *  mark can take the count to 0 while the reader types in a box of the page. */
export function InboxCountBadge({ count }: { count: number }): ReactNode {
  const badge = useKept(count === 0 ? undefined : true);
  return badge === undefined ? null : (
    <span
      className={`rounded-full px-1.5 py-0.5 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
      hidden={badge.hidden}
    >
      {count}
    </span>
  );
}
