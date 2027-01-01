import { type ReactNode, useMemo } from "react";

import { FittingTabs } from "../../components/FittingTabs";
import { type IssueTabRowProps, useIssueTabs } from "../issue/issue-tab-list";
import { OutlineControl } from "../issue/OutlineControl";
import { tabBindings } from "../issue/tab-chords";
import type { IssueTab } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { useMediaQuery } from "../shell/useDialog";
import { usePageEscape } from "./usePageEscape";
import { useViewCounts } from "./useViewCounts";

const ONE_CONTROL_QUERY = "(width <= 1024px)";
// From here on the list of the conversation stands beside the tree (`contentsInSheet` of the tree).
const OUTLINE_QUERY = "(width < 1024px)";

// The row has eight tabs. These two leave the page when Details holds all that their panels show;
// until then the menu keeps them in reach.
const IN_MENU: ReadonlySet<IssueTab> = new Set(["activity", "collaborators"]);

/** The conversation and the views drawn from it. */
const OUTLINED: ReadonlySet<IssueTab> = new Set([
  "conversation",
  "spec",
  "verification",
  "decisions",
  "plan",
]);

/** Today's page opens Dashboard by no key. */
const CHORDS = tabBindings([{ keys: "t w", label: "Dashboard tab", tab: "dashboard" }]);

export function NewIssueTabs(row: IssueTabRowProps): ReactNode {
  const every = useIssueTabs(row, useViewCounts(row.issue, row.page.views));
  // The children stand over the panels, in `ChildrenSection`.
  const tabs = useMemo(() => every.filter((tab) => tab.id !== "children"), [every]);
  const outlined =
    useMediaQuery(OUTLINE_QUERY) && row.page.tree === true && OUTLINED.has(row.activeTab);
  const box = usePageEscape<HTMLDivElement>(row);
  useKeymap("issue", CHORDS);
  return (
    <div data-testid="issue-tabs" ref={box}>
      <FittingTabs
        activeTab={row.activeTab}
        ariaLabel="Issue detail"
        asMenu={useMediaQuery(ONE_CONTROL_QUERY)}
        compact
        idPrefix="issue"
        inMenu={IN_MENU}
        onBeforeTabChange={row.onBeforeTabChange}
        onSelect={row.onSelect}
        subject={row.issue.key}
        tabs={tabs}
      >
        {outlined ? (
          <div className="ml-auto flex shrink-0 self-center">
            <OutlineControl issue={row.issue} />
          </div>
        ) : null}
      </FittingTabs>
    </div>
  );
}
