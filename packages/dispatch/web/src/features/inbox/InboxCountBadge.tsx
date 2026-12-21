import type { ReactNode } from "react";

import { railNeedsYouBadgeBg, railNeedsYouBadgeText } from "../../theme/shell-classes";

/** The Inbox's one number as a badge beside the word Inbox: the navigation's and the phone Inbox
 *  bar's, one colour for one meaning, since the count is what waits on the reader. Nothing at 0.
 *  In the phone bar (`onScale`), which row 7 audits, it is padded 4 px on every side, the design
 *  language's spacing step; the navigation's keeps its own padding, which no row audits, so this
 *  task moves no other page's sidebar. */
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
