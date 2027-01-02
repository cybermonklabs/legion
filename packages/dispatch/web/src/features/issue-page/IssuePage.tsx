import type { ReactNode } from "react";

import { PageWordsProvider } from "../../components/tooltips";
import { IssuePage as OneIssuePage } from "../issue/IssuePage";
import { NEW_FRAME, PAGE_WORDS } from "./NewIssueFrame";
import { FollowingReaderActsProvider } from "./reader-acts";

export function IssuePage(): ReactNode {
  return (
    <FollowingReaderActsProvider>
      <PageWordsProvider words={PAGE_WORDS}>
        <OneIssuePage {...NEW_FRAME} />
      </PageWordsProvider>
    </FollowingReaderActsProvider>
  );
}
