import type { ReactNode } from "react";

import { badgeBlocking } from "../../theme/shell-classes";

/** The "events newer than your last read" marker a project list row and a board card share. */
export function UnreadDot(): ReactNode {
  return <span aria-hidden className={`size-2 rounded-full ${badgeBlocking.bg}`} title="Unread" />;
}
