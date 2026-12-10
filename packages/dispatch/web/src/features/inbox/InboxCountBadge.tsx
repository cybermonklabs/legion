import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";
import { useKept } from "../refs/picker-dom";

/** The Inbox's one number as a badge beside the word Inbox: the navigation's and the phone Inbox
 *  bar's, one colour for one meaning, since the count is what waits on the reader. Nothing at 0.
 *  Once drawn, the badge stays mounted and is `hidden` at 0: a thread's read mark can take the
 *  count to 0 while the reader types in a box of the page, and Chromium ends the run of typing
 *  that one undo takes back when a node leaves the page between two keys
 *  (`refs/picker-dom.tsx`). */
export function InboxCountBadge({ count }: { count: number }): ReactNode {
  const drawn = useKept(count === 0 ? undefined : true) === true;
  if (!drawn) return null;
  return (
    <span
      className={`rounded-full px-1.5 py-0.5 text-xs ${railNeedsYouBadgeBg} ${railNeedsYouBadgeText}`}
      hidden={count === 0}
    >
      {count}
    </span>
  );
}
