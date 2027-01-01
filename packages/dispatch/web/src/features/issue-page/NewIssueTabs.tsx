import type { ReactNode } from "react";

import { FittingTabs } from "../../components/FittingTabs";
import { type IssueTabRowProps, useIssueTabs } from "../issue/issue-tab-list";
import type { IssueTab } from "../refs/page-routes";
import { useMediaQuery } from "../shell/useDialog";

const ONE_CONTROL_QUERY = "(width <= 1024px)";

// The row has eight tabs. These three leave the page when Details and the head of the body hold
// all that their panels show; until then the menu keeps them in reach.
const IN_MENU: ReadonlySet<IssueTab> = new Set(["children", "activity", "collaborators"]);

export function NewIssueTabs(row: IssueTabRowProps): ReactNode {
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
        onSelect={row.onSelect}
        tabs={useIssueTabs(row)}
      />
    </div>
  );
}
