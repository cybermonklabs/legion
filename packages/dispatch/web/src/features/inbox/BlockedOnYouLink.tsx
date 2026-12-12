/**
 * The project page's `Blocked on you · N` pill, which counts what waits for the reader by
 * `waitingOnYou`'s rule (`BlockedOnYou.tsx`). A file of its own, apart from that rule, because
 * the shell's `Needs you N` reads the rule (`useNeedsYouCount`, through `useInboxCount.ts`) and
 * draws none of this: a module's every function goes where the module goes, so a module that
 * needs only the rule imports it without this component. Only the project page
 * (`ProjectPage.tsx`) draws this.
 */

import { surfaceMutedStrongBg, textSecondaryHoverToPrimary } from "@legion/design/theme/classes";
import { textSecondaryOnSurface } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { InboxRow } from "../../api/types";
import { waitingOnYou } from "./BlockedOnYou";

/** The project page's `Blocked on you · N` pill, linking to the Inbox: the reader's own
 *  questions over the project's rows, and no credential request, since a request belongs to no
 *  project. Absent while nothing waits on the reader. */
export function BlockedOnYou({
  asks,
  className,
  viewer,
}: {
  asks: readonly InboxRow[];
  className?: string;
  /** The signed-in person's lowercase login, whose questions this counts; nothing is counted
   *  until the caller's `/auth/whoami` read resolves. */
  viewer: string | undefined;
}): ReactNode {
  const count = waitingOnYou(asks, viewer).length;
  if (count === 0) return null;
  return (
    <Link
      className={`${className ?? ""} inline-flex min-h-11 items-center rounded-full px-3 type-meta font-medium md:min-h-9 md:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface} ${textSecondaryHoverToPrimary}`}
      to="/"
    >
      Blocked on you · {count}
    </Link>
  );
}
