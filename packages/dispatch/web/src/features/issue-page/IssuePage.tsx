import { type ReactNode, use, useDeferredValue } from "react";

import { PageWordsProvider } from "../../components/tooltips";
import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import { TODAYS_FRAME } from "../issue/TodaysIssueFrame";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";

let newFrame: Promise<typeof import("./NewIssueFrame")> | undefined;

// One promise for every draw, as `use` needs, and one for the whole frame: a part that loaded by
// itself would suspend the page that stands, and end its watch of what the reader has done.
function importNewFrame() {
  newFrame ??= import("./NewIssueFrame");
  return newFrame;
}

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  // A choice made in another browser tab reaches an open page. Deferred, it leaves the page as it
  // stands, with the line being written, until the other frame's code is here.
  const drawn = useDeferredValue(choice);
  const page = drawn === "outline" ? use(importNewFrame()) : undefined;
  return (
    <FollowingReaderActsProvider choice={drawn}>
      <PageWordsProvider words={page?.PAGE_WORDS ?? null}>
        <OneIssuePage {...(page?.NEW_FRAME ?? TODAYS_FRAME)} />
      </PageWordsProvider>
    </FollowingReaderActsProvider>
  );
}
