/**
 * The project page's `Blocked on you · N` pill, which draws the count of the project's asks that
 * wait on the reader (`projectAsksWaitingCountQuery`, by `waitingOnYou`'s rule in
 * `BlockedOnYou.tsx`). Only the project page (`ProjectPage.tsx`) draws this.
 */

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "@legion/design/theme/classes";
import { textSecondaryOnSurface } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

/** The project page's `Blocked on you · N` pill, linking to the Inbox: the reader's own
 *  questions on the project, and no credential request, since a request belongs to no project.
 *  Absent while nothing waits on the reader, and while the count has not answered
 *  (`undefined`), which no number is drawn from. */
export function BlockedOnYou({
  className,
  count,
}: {
  className?: string;
  count: number | undefined;
}): ReactNode {
  if (count === undefined || count === 0) return null;
  return (
    <Link
      className={`${className ?? ""} inline-flex min-h-11 items-center rounded-full px-3 text-xs font-medium md:min-h-9 md:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary}`}
      to="/"
    >
      Blocked on you · {count}
    </Link>
  );
}
