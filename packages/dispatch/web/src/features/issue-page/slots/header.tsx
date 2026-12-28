import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode } from "react";

import { userStateQuery } from "../../../api/queries";
import { issuePriority } from "../../issue/issue-priority";
import type { RefusedRow } from "../../issue/IssueSidebar";
import { stateForIssue } from "../../issue/pins";
import { useIssuePriority } from "../../issue/useIssuePriority";
import { IssueHeader } from "../IssueHeader";
import { NoTooltips } from "../NoTooltips";
import type { SlotProps } from "../slot-props";
import { useHeaderKeys } from "../useHeaderKeys";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

interface SidebarActions {
  readonly onOpenParent?: () => void;
  readonly onRevealCode?: () => void;
  readonly sidebarRefusals?: readonly RefusedRow[];
}

export function HeaderSlot({
  issue,
  onOpenParent,
  onRevealCode,
  sidebarRefusals,
}: SlotProps & SidebarActions): ReactNode {
  return (
    <HeaderContents
      issue={issue}
      onOpenParent={onOpenParent}
      onRevealCode={onRevealCode}
      sidebarRefusals={sidebarRefusals}
    />
  );
}

const HeaderContents = memo(function HeaderContents({
  issue,
  onOpenParent,
  onRevealCode,
  sidebarRefusals,
}: Pick<SlotProps, "issue"> & SidebarActions): ReactNode {
  const state = useQuery(userStateQuery());
  const issueState = stateForIssue(state.data, issue.key);
  const writes = useIssueHeaderWrites(issue, issueState);
  const priorityWrite = useIssuePriority(issue.key, issuePriority(issue));
  useHeaderKeys(priorityWrite);
  return (
    <NoTooltips>
      <IssueHeader
        isClosed={issue.closed_at !== null}
        issue={issue}
        onOpenField={onOpenParent}
        onRevealCode={onRevealCode}
        priorityWrite={priorityWrite}
        sidebarRefusals={sidebarRefusals}
        state={issueState}
        writes={writes}
      />
    </NoTooltips>
  );
});
