import type { ReactNode } from "react";

import { pageQuietText } from "../../theme/shell-classes";
import { pageChrome } from "../issue-page/page-structure";

/** The heading of a Dashboard part, in the page's own words. */
export function DashboardPartHeading({
  children,
  className = `text-xs font-semibold ${pageQuietText}`,
}: {
  children: ReactNode;
  className?: string;
}): ReactNode {
  return (
    <h2 className={className} data-dashboard-heading="" {...pageChrome}>
      {children}
    </h2>
  );
}
