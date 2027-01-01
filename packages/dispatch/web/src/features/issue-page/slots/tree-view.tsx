import { lazy, type ReactNode, Suspense, useCallback } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec, roleDocument } from "../../../api/issue-cache";
import type { IssueDetails } from "../../../api/types";
import {
  type ConversationPage,
  useConversationPage,
} from "../../conversation-tree/conversation-switch";
import type { TreeViewName, ViewPlan } from "../../conversation-tree/views/TreeView";
import { treeRowPath } from "../../refs/page-routes";

const TreeViewTab = lazy(() => import("../../conversation-tree/TreeViewTab"));

export function useIssueConversationPage(issue: IssueDetails): ConversationPage {
  const { search } = useLocation();
  return useConversationPage(
    issue.key,
    issue,
    { spec: primarySpec(issue), verification: roleDocument(issue, "verification") },
    search
  );
}

export function TreeViewPart({
  issue,
  onDrawn,
  plan,
  view,
}: {
  readonly issue: IssueDetails;
  readonly onDrawn?: () => void;
  readonly plan?: ViewPlan;
  readonly view: TreeViewName;
}): ReactNode {
  const navigate = useNavigate();
  const hrefOf = useCallback((rowId: string) => treeRowPath(issue.key, rowId), [issue.key]);
  const onOpen = useCallback(
    (rowId: string) => navigate(treeRowPath(issue.key, rowId)),
    [issue.key, navigate]
  );
  return (
    <Suspense fallback={null}>
      <TreeViewTab
        hrefOf={hrefOf}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        onDrawn={onDrawn}
        onOpen={onOpen}
        plan={plan}
        view={view}
        visible
      />
    </Suspense>
  );
}
