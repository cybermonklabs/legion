import { type ReactNode, useMemo } from "react";

import { FittingTabs, TABS_END_ATTRIBUTE } from "../../components/FittingTabs";
import { useKeymap } from "../../hooks/keymap";
import { useMediaQuery } from "../../hooks/useDialog";
import { pagePaperBg } from "../../theme/classes";
import { type IssueTabRowProps, useIssueTabs } from "../issue/issue-tab-list";
import { OutlineControl } from "../issue/OutlineControl";
import { tabBindings } from "../issue/tab-chords";
import type { IssueTab } from "../refs/page-routes";
import { FILTER_ROW_ATTRIBUTE, useViewRowHeight } from "./identity-block";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";
import { useShortcutHelpOpener } from "./shortcut-help-opener";
import { usePageEscape } from "./usePageEscape";
import { useViewCounts } from "./useViewCounts";

const ONE_CONTROL_QUERY = "(width <= 1024px)";
const OUTLINE_QUERY = "(width < 1024px)";

const OFF_THE_ROW: Readonly<Partial<Record<IssueTab, string>>> = {
  activity: "Activity",
  children: "Children",
  collaborators: "Collaborators",
  graph: CONTROL_LABELS.graph,
};

const OUTLINED: ReadonlySet<IssueTab> = new Set([
  "conversation",
  "spec",
  "verification",
  "decisions",
  "plan",
  "graph",
]);

const CHORDS = tabBindings([{ keys: "t w", label: "Dashboard tab", tab: "dashboard" }]);

export function NewIssueTabs(row: IssueTabRowProps): ReactNode {
  const every = useIssueTabs(row, useViewCounts(row.issue, row.page.views));
  const tabs = useMemo(() => every.filter((tab) => OFF_THE_ROW[tab.id] === undefined), [every]);
  const outlined =
    useMediaQuery(OUTLINE_QUERY) && row.page.tree === true && OUTLINED.has(row.activeTab);
  const box = usePageEscape<HTMLDivElement>(row);
  useViewRowHeight(box);
  useKeymap("issue", CHORDS);
  const oneControl = useMediaQuery(ONE_CONTROL_QUERY);
  const openKeys = useShortcutHelpOpener();
  return (
    <div
      className={`${pagePaperBg} max-[761px]:sticky max-[761px]:top-0 max-[761px]:z-(--layer-page-bar) max-[761px]:-mx-3 max-[761px]:px-3`}
      data-testid="issue-tabs"
      ref={box}
      {...{ [FILTER_ROW_ATTRIBUTE]: "" }}
    >
      <FittingTabs
        activeTab={row.activeTab}
        ariaLabel="Issue detail"
        asMenu={oneControl}
        compact
        idPrefix="issue"
        onBeforeTabChange={row.onBeforeTabChange}
        onSelect={row.onSelect}
        openOffRow={OFF_THE_ROW[row.activeTab]}
        subject={row.issue.key}
        tabs={tabs}
      >
        {outlined ? (
          <div className="ml-auto flex shrink-0 self-center">
            <OutlineControl issue={row.issue} />
          </div>
        ) : null}
        {oneControl || openKeys === undefined ? null : (
          <div className="ml-auto flex shrink-0 self-center" {...{ [TABS_END_ATTRIBUTE]: "" }}>
            <PageButton onClick={openKeys}>{CONTROL_LABELS.keys}</PageButton>
          </div>
        )}
      </FittingTabs>
    </div>
  );
}
