import type { ReactNode } from "react";

import { Tabs } from "../../components/Tabs";
import { type IssueTabRowProps, useIssueTabs } from "./issue-tab-list";

export function IssueTabs(row: IssueTabRowProps): ReactNode {
  return (
    <div data-testid="issue-tabs">
      <Tabs
        activeTab={row.activeTab}
        ariaLabel="Issue detail"
        compact
        idPrefix="issue"
        onBeforeTabChange={row.onBeforeTabChange}
        onOpenTabPress={row.onOpenTabPress}
        onSelect={row.onSelect}
        oneLine
        subject={row.issue.key}
        tabs={useIssueTabs(row)}
      />
    </div>
  );
}
