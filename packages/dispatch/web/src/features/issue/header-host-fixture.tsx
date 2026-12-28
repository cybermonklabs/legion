import { type ReactNode, useState } from "react";

import type { Artifact, IssueDetails, UserIssueState } from "../../api/types";
import { idlePriorityWrite } from "./header-fixture";
import { IssueReferencedBy } from "./IssueReferencedBy";
import { IssueHeader } from "./IssueHeader";
import { stateForIssue } from "./pins";

/**
 * For unit tests only: today's header with the box its sidebar's groups are drawn into, as the
 * page hands it one (`IssuePage`). Every property stands in the sidebar now (the design's Part 2,
 * 11.2), so a header drawn with no slot draws none of them. `state` is the viewer's state of the
 * issue, by default unread and unpinned; `documentArtifact` is the primary document whose approval
 * the sidebar's Review group draws, by default none.
 */
export function HeaderWithSidebar({
  documentArtifact,
  isClosed = false,
  issue,
  state = stateForIssue(undefined, issue.key),
}: {
  documentArtifact?: Artifact;
  isClosed?: boolean;
  issue: IssueDetails;
  state?: UserIssueState;
}): ReactNode {
  const [sidebar, setSidebar] = useState<HTMLElement | null>(null);
  return (
    <>
      <IssueHeader
        documentArtifact={documentArtifact}
        isClosed={isClosed}
        issue={issue}
        priorityWrite={idlePriorityWrite}
        sidebar={sidebar}
        state={state}
      />
      <aside aria-label="Issue properties" data-issue-sidebar-slot="" ref={setSidebar} />
      <IssueReferencedBy issue={issue} />
    </>
  );
}
