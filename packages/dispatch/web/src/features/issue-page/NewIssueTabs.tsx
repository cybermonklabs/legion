import { type ReactNode, useMemo } from "react";

import { FittingTabs } from "../../components/FittingTabs";
import { type IssueTabRowProps, useIssueTabs } from "../issue/issue-tab-list";
import type { IssueTab } from "../refs/page-routes";
import { useMediaQuery } from "../shell/useDialog";
import { useViewCounts } from "./useViewCounts";

const ONE_CONTROL_QUERY = "(width <= 1024px)";

// The row has eight tabs. These two leave the page when Details holds all that their panels show;
// until then the menu keeps them in reach.
const IN_MENU: ReadonlySet<IssueTab> = new Set(["activity", "collaborators"]);

export function NewIssueTabs(row: IssueTabRowProps): ReactNode {
  const every = useIssueTabs(row, useViewCounts(row.issue, row.page.views));
  // The children stand over the panels, in `ChildrenSection`.
  const tabs = useMemo(() => every.filter((tab) => tab.id !== "children"), [every]);
  return (
    <div data-testid="issue-tabs">
      <FittingTabs
        activeTab={row.activeTab}
        ariaLabel="Issue detail"
        asMenu={useMediaQuery(ONE_CONTROL_QUERY)}
        compact
        idPrefix="issue"
        inMenu={IN_MENU}
        onBeforeTabChange={row.onBeforeTabChange}
        onOpenTabPress={row.onOpenTabPress}
        onSelect={row.onSelect}
        subject={row.issue.key}
        tabs={tabs}
      />
    </div>
  );
}
