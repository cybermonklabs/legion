import { type ReactNode, useMemo } from "react";

import { FittingTabs, TABS_END_ATTRIBUTE } from "../../components/FittingTabs";
import { pagePaperBg } from "../../theme/classes";
import { type IssueTabRowProps, useIssueTabs } from "../issue/issue-tab-list";
import { OutlineControl } from "../issue/OutlineControl";
import { tabBindings } from "../issue/tab-chords";
import type { IssueTab } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { useMediaQuery } from "../shell/useDialog";
import { FILTER_ROW_ATTRIBUTE, useViewRowHeight } from "./identity-block";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS } from "./page-words";
import { useShortcutHelpOpener } from "./shortcut-help-opener";
import { usePageEscape } from "./usePageEscape";
import { useViewCounts } from "./useViewCounts";

const ONE_CONTROL_QUERY = "(width <= 1024px)";
// From here on the list of the conversation stands beside the tree (`contentsInSheet` of the tree).
const OUTLINE_QUERY = "(width < 1024px)";

const OFF_THE_ROW: ReadonlySet<IssueTab> = new Set(["activity", "children", "collaborators"]);

const IN_MENU: ReadonlySet<IssueTab> = new Set();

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
  const tabs = useMemo(() => every.filter((tab) => !OFF_THE_ROW.has(tab.id)), [every]);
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
        {oneControl || openKeys === undefined ? null : (
          <div className="ml-auto flex shrink-0 self-center" {...{ [TABS_END_ATTRIBUTE]: "" }}>
            <PageButton onClick={openKeys}>{CONTROL_LABELS.keys}</PageButton>
          </div>
        )}
      </FittingTabs>
    </div>
  );
}
