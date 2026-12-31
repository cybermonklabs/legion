import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { CommentDelivery } from "../../api/types";
import { CommentDeliveryList, useMentionRetry } from "../conversation/CommentDeliveryList";
import { commentDeliveries } from "../conversation/conversation-model";
import { failedMentions, withAnswer } from "../conversation/delivery";
import { useAgentText } from "../refs/AgentName";
import type { TreeRow } from "./assemble";
import { type ConversationNode, nodeAddress } from "./conversation-wire";
import { patchRead } from "./useNodeActs";

function withRetried(node: ConversationNode, answer: CommentDelivery): ConversationNode {
  const { failed_deliveries: held = [], ...rest } = node;
  const failed = failedMentions(withAnswer(held, answer));
  return failed.length === 0 ? rest : { ...rest, failed_deliveries: failed };
}

export function TreeMentionFailures({
  issueKey,
  row,
}: {
  readonly issueKey: string;
  readonly row: TreeRow;
}): ReactNode {
  const queryClient = useQueryClient();
  const agentText = useAgentText(row.node);
  const retry = useMentionRetry(agentText, (answer) => {
    if (answer === null) return;
    patchRead(
      queryClient,
      issueKey,
      new Map([[nodeAddress(row.node), (node: ConversationNode) => withRetried(node, answer)]])
    );
  });
  const failed = commentDeliveries(failedMentions(row.node.failed_deliveries ?? []));
  return failed.length === 0 ? null : (
    <CommentDeliveryList
      comment={{ body: row.text, body_tree: row.tree }}
      deleted={null}
      deliveries={failed}
      fit="line"
      onRetry={retry.press}
      retrying={retry.retrying}
    />
  );
}
