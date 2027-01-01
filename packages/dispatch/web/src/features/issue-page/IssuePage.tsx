import { lazy, type ReactNode } from "react";

import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import type { IssuePageFrame } from "../issue/issue-frame";
import { TODAYS_FRAME } from "../issue/TodaysIssueFrame";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { IssuePageChoice } from "./stored-choice";

const FRAMES: Readonly<Record<IssuePageChoice, IssuePageFrame>> = {
  outline: { Frame: lazy(() => import("./NewIssueFrame")), dashboard: "new" },
  tabs: TODAYS_FRAME,
};

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  return (
    <FollowingReaderActsProvider choice={choice}>
      <OneIssuePage key={choice} {...FRAMES[choice]} />
    </FollowingReaderActsProvider>
  );
}
