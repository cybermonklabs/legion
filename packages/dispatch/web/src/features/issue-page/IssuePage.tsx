import { lazy, type ReactNode, useDeferredValue } from "react";

import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import type { IssuePageFrame } from "../issue/issue-frame";
import { TODAYS_FRAME } from "../issue/TodaysIssueFrame";
import { openedOnNewPage } from "../refs/page-routes";
import { useIssuePageChoice } from "./choice";
import { NoTooltips } from "./NoTooltips";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { IssuePageChoice } from "./stored-choice";

const importNewFrame = () => import("./NewIssueFrame");

const FRAMES: Readonly<Record<IssuePageChoice, IssuePageFrame>> = {
  outline: {
    Frame: lazy(importNewFrame),
    TabRow: lazy(() => importNewFrame().then((frame) => ({ default: frame.NewIssueTabs }))),
    OverPanels: lazy(() => importNewFrame().then((frame) => ({ default: frame.ChildrenSection }))),
    contentsInSheet: true,
    dashboard: "new",
    inset: "px-3 pt-2 min-[761px]:px-6",
    opened: openedOnNewPage,
    root: { "data-issue-page": "" },
  },
  tabs: TODAYS_FRAME,
};

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  // A choice made in another browser tab reaches an open page. Deferred, it leaves the page as it
  // stands, with the line being written, until the other frame's code is here.
  const drawn = useDeferredValue(choice);
  return (
    <FollowingReaderActsProvider choice={drawn}>
      <NoTooltips off={drawn === "outline"}>
        <OneIssuePage {...FRAMES[drawn]} />
      </NoTooltips>
    </FollowingReaderActsProvider>
  );
}
