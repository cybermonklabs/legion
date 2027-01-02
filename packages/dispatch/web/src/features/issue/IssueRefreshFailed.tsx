import type { Artifact } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { type PageRead, usePageRead } from "../../api/page-error";
import { RefreshFailed } from "../../components/RefreshFailed";
import { useShownRowReads } from "../../hooks/row-reads";
import { useReadAgainOnceBack } from "../../hooks/useReadAgainOnceBack";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { usePlanSteps } from "../plan/ServingSteps";

export function IssueRefreshFailed({
  drawsTree,
  issueKey,
  plan,
  reads,
}: {
  readonly drawsTree: boolean;
  readonly issueKey: string;
  readonly plan: Artifact | undefined;
  readonly reads: readonly PageRead[];
}): ReactNode {
  const query = conversationTreeQuery(issueKey);
  const tree = useQuery({ ...query, enabled: false, select: () => null });
  const treeRead = usePageRead(query.queryKey, tree);
  const planSteps = usePlanSteps(plan, drawsTree);
  const rowReads = useShownRowReads();
  useReadAgainOnceBack(reads);
  const treeDrawn = plan === undefined ? drawsTree : planSteps.drawsTree;
  return (
    <RefreshFailed
      className="mb-3"
      reads={[
        ...reads,
        ...(treeDrawn ? [treeRead] : []),
        ...(plan === undefined ? [] : [planSteps.blocksRead]),
        ...rowReads,
      ]}
      what="this issue"
    />
  );
}
