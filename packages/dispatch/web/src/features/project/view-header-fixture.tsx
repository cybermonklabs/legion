import { type ReactNode, useState } from "react";

import { IssueViewHeader } from "./IssueViewTabs";

/**
 * The project page's header as the Issues tab meets it, for a row that draws the tab, or a part
 * of it, without the page: a `header` before `children` whose element is the View group the tab
 * draws its Table and Board switch and the Board's toggles in (`IssueViewHeader`), as
 * `ProjectPage` hands it. The group is set once the header is drawn, so the controls come a
 * commit after the first, as on the page.
 */
export function InProjectHeader({ children }: { children: ReactNode }): ReactNode {
  const [group, setGroup] = useState<HTMLElement | null>(null);
  return (
    <>
      <header ref={setGroup} />
      <IssueViewHeader.Provider value={group}>{children}</IssueViewHeader.Provider>
    </>
  );
}
