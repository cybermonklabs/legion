import type { ReactNode } from "react";

import type { IssueDetails } from "../../../api/types";
import { IssueLabels } from "../IssueLabels";
import { SidebarGroup } from "../IssueSidebar";

/** The issue's labels, saved as one set when the popover closes, as each page writes them. */
export interface SidebarLabels {
  readonly save: (labels: string[]) => Promise<unknown>;
  readonly saving: boolean;
}

/** The sidebar's Labels group (the design's Part 2, 11.2): the issue's labels and the control
 *  that edits them, with no row label of its own, since the group's name says it. */
export function SidebarLabelsGroup({
  isClosed,
  issue,
  labels,
  listMax,
}: {
  isClosed: boolean;
  issue: IssueDetails;
  labels: SidebarLabels;
  listMax: number;
}): ReactNode {
  return (
    <SidebarGroup title="Labels">
      <div className="min-w-0 max-w-full">
        <IssueLabels
          disabled={isClosed}
          externalLinks={issue.external_links ?? []}
          // Inside `NoTooltips` the control the group draws while the issue has no label says
          // what it does, "Add a label", and its name ends with the issue's key, as the
          // Advances row's "Add a priority to" followed by the key does, so a voice user
          // saying what they read presses it (WCAG 2.5.3). The new page's key `l` finds it
          // by that name (`slots/sidebar.tsx`).
          issueKey={issue.key}
          labels={issue.labels ?? []}
          listMax={listMax}
          onSave={labels.save}
          project={issue.project}
          saving={labels.saving}
          variant="sidebar"
        />
      </div>
    </SidebarGroup>
  );
}
