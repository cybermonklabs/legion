import { type ReactNode, use, useDeferredValue } from "react";

import { PageWordsProvider } from "../../components/tooltips";
import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import { TODAYS_FRAME } from "../issue/TodaysIssueFrame";
import { useIssuePageChoice } from "./choice";
import { useChoiceKeepsPlace } from "./choice-keeps-place";
import { FollowingReaderActsProvider } from "./reader-acts";
import { useTodaysReadFirst } from "./todays-read-first";

let newFrame: Promise<typeof import("./NewIssueFrame")> | undefined;

function importNewFrame() {
  newFrame ??= import("./NewIssueFrame");
  return newFrame;
}

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  const drawn = useDeferredValue(choice);
  useChoiceKeepsPlace(choice, drawn);
  useTodaysReadFirst(drawn);
  const page = drawn === "outline" ? use(importNewFrame()) : undefined;
  return (
    <FollowingReaderActsProvider choice={drawn}>
      <PageWordsProvider words={page?.PAGE_WORDS ?? null}>
        <OneIssuePage {...(page?.NEW_FRAME ?? TODAYS_FRAME)} />
      </PageWordsProvider>
    </FollowingReaderActsProvider>
  );
}
