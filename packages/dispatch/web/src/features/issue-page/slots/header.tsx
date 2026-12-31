import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode } from "react";

import { primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { PlannedChanges } from "../../going/page/Planned";
import { issuePriority } from "../../issue/issue-priority";
import { stateForIssue } from "../../issue/pins";
import { useIssuePriority } from "../../issue/useIssuePriority";
import { useOpenDetailsAt } from "../details-rows";
import { IssueHeader } from "../IssueHeader";
import { NoTooltips } from "../NoTooltips";
import type { SlotProps } from "../slot-props";
import { useHeaderKeys } from "../useHeaderKeys";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

export function HeaderSlot({ issue }: SlotProps): ReactNode {
  return <HeaderContents issue={issue} />;
}

const HeaderContents = memo(function HeaderContents({
  issue,
}: Pick<SlotProps, "issue">): ReactNode {
  const state = useQuery(userStateQuery());
  const issueState = stateForIssue(state.data, issue.key);
  const writes = useIssueHeaderWrites(issue, issueState);
  const priorityWrite = useIssuePriority(issue.key, issuePriority(issue));
  useHeaderKeys(priorityWrite, writes);
  const openDetailsAt = useOpenDetailsAt();
  return (
    <NoTooltips>
      <IssueHeader
        documentArtifact={primarySpec(issue)}
        isClosed={issue.closed_at !== null}
        issue={issue}
        onOpenField={(field) => openDetailsAt(field, true)}
        onOpenLabels={() => openDetailsAt("labels")}
        priorityWrite={priorityWrite}
        state={issueState}
        writes={writes}
      />
      <PlannedChanges item={issue.key} />
    </NoTooltips>
  );
});
