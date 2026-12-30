import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { type PageRead, usePageRead } from "../../api/page-error";
import { RefreshFailed } from "../../components/RefreshFailed";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";

export function IssueRefreshFailed({
  drawsTree,
  issueKey,
  reads,
}: {
  readonly drawsTree: boolean;
  readonly issueKey: string;
  readonly reads: readonly PageRead[];
}): ReactNode {
  const query = conversationTreeQuery(issueKey);
  const tree = useQuery({ ...query, enabled: false, select: () => null });
  const treeRead = usePageRead(query.queryKey, tree);
  return (
    <RefreshFailed
      className="mb-3"
      reads={drawsTree ? [...reads, treeRead] : reads}
      what="this issue"
    />
  );
}
