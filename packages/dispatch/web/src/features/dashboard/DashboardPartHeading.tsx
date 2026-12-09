import type { ReactNode } from "react";

import { pageQuietText } from "../../theme/shell-classes";
import { pageChrome } from "../issue-page/page-structure";

/** The heading of one of Dashboard's parts - the phase track, the tiles, the agents at work - in
 *  the page's own words, in sentence case: the design language draws no word in capitals (the
 *  design's Part 3, 15.1; the triage's item 46). */
export function DashboardPartHeading({ children }: { children: ReactNode }): ReactNode {
  return (
    <h2
      className={`text-xs font-semibold ${pageQuietText}`}
      data-dashboard-heading=""
      {...pageChrome}
    >
      {children}
    </h2>
  );
}
