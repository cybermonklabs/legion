import type { ReactNode } from "react";

import { useChildIssuePages } from "../../api/issue-child-branch";
import type { IssueDetails } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { ChildBranchOwner, ChildPageStatus, ChildRows } from "./ChildRows";

export function ChildrenTab({ issue }: { issue: IssueDetails }): ReactNode {
  const page = useChildIssuePages(issue.key, issue.key);
  const children = page.items;
  return children?.length === 0 ? (
    <EmptyState
      elementTiming="issue-panel-empty"
      label="Children empty state"
      message="No child issues"
    />
  ) : (
    <ChildBranchOwner.Provider value={issue.key}>
      {children === undefined ? null : <ChildRows items={children} level={0} />}
      <ChildPageStatus page={page} parent={issue.key} />
    </ChildBranchOwner.Provider>
  );
}
