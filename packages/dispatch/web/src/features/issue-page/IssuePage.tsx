import { type ReactNode, use, useDeferredValue } from "react";

import { PageWordsProvider } from "../../components/tooltips";
import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";
import { loadedTodaysFrame, loadTodaysFrame } from "./todays-frame-load";
import { useTodaysReadFirst } from "./todays-read-first";

let newFrame: Promise<typeof import("./NewIssueFrame")> | undefined;

function importNewFrame() {
  newFrame ??= import("./NewIssueFrame");
  return newFrame;
}

export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  const drawn = useDeferredValue(choice);
  useTodaysReadFirst(drawn);
  const page = drawn === "outline" ? use(importNewFrame()) : undefined;
  const frame = page?.NEW_FRAME ?? (loadedTodaysFrame() ?? use(loadTodaysFrame())).TODAYS_FRAME;
  return (
    <FollowingReaderActsProvider choice={drawn}>
      <PageWordsProvider words={page?.PAGE_WORDS ?? null}>
        <OneIssuePage {...frame} />
      </PageWordsProvider>
    </FollowingReaderActsProvider>
  );
}
