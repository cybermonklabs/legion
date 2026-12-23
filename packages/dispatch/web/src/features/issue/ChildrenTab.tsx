import type { ReactNode } from "react";

import type { IssueDetails } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { ChildRows } from "./ChildRows";

export function ChildrenTab({ issue }: { issue: IssueDetails }): ReactNode {
  const children = issue.children ?? [];
  return children.length === 0 ? (
    <EmptyState
      elementTiming="issue-panel-empty"
      label="Children empty state"
      message="No child issues"
    />
  ) : (
    <ChildRows items={children} level={0} />
  );
}
