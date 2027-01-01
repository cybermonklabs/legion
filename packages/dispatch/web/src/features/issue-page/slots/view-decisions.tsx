import { type ReactNode, useEffect } from "react";

import { DecisionsPanel } from "../../issue/DecisionsPanel";
import type { ViewSlotProps } from "./stage";
import { TreeViewPart, useIssueConversationPage } from "./tree-view";

export function ViewDecisionsSlot({ issue, onAddressDrawn }: ViewSlotProps): ReactNode {
  const { views } = useIssueConversationPage(issue);
  useEffect(() => onAddressDrawn(true), [onAddressDrawn]);
  return (
    <div className="space-y-6" data-view-decisions="">
      {views === "tree" || views === "both" ? (
        <TreeViewPart issue={issue} view="decisions" />
      ) : null}
      {views === "wait" ? null : (
        <DecisionsPanel
          artifacts={issue.artifacts ?? []}
          besideTree={views !== "today"}
          isClosed={issue.closed_at !== null}
          issueKey={issue.key}
        />
      )}
    </div>
  );
}
