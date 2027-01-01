import { lazy, type ReactNode, use, useDeferredValue } from "react";

import { PageWordsProvider } from "../../components/tooltips";
import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import type { IssuePageFrame } from "../issue/issue-frame";
import { TODAYS_FRAME } from "../issue/TodaysIssueFrame";
import { openedOnNewPage } from "../refs/page-routes";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { IssuePageChoice } from "./stored-choice";

let newFrame: Promise<typeof import("./NewIssueFrame")> | undefined;

// One promise for every draw, as `use` needs. The page's words come with the frame, so a reader of
// the other frame does not load them.
function importNewFrame() {
  newFrame ??= import("./NewIssueFrame");
  return newFrame;
}

const FRAMES: Readonly<Record<IssuePageChoice, IssuePageFrame>> = {
  outline: {
    Decisions: lazy(() =>
      importNewFrame().then((frame) => ({ default: frame.DecisionsPartsPanel }))
    ),
    Frame: lazy(importNewFrame),
    TabRow: lazy(() => importNewFrame().then((frame) => ({ default: frame.NewIssueTabs }))),
    OverPanels: lazy(() => importNewFrame().then((frame) => ({ default: frame.ChildrenSection }))),
    contentsInSheet: true,
    dashboard: "new",
    detailsHoldHistory: true,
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
  const words = drawn === "outline" ? use(importNewFrame()).PAGE_WORDS : null;
  return (
    <FollowingReaderActsProvider choice={drawn}>
      <PageWordsProvider words={words}>
        <OneIssuePage {...FRAMES[drawn]} />
      </PageWordsProvider>
    </FollowingReaderActsProvider>
  );
}
