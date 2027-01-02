import type { CommentDelivery } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import type { ThreadAnswer } from "../conversation/conversation-model";
import { failedMentions, withAnswer } from "../conversation/delivery";
import { MentionFailures } from "../conversation/MentionFailures";
import type { TreeRow } from "./assemble";
import { type ConversationNode, conversationTreeKey, nodeAddress } from "./conversation-wire";
import { patchRead } from "./tree-read-patch";

/** The server leaves out a failed attempt whose post its agent answered. */
const NO_ANSWERS: readonly ThreadAnswer[] = [];

function withRetried(node: ConversationNode, answer: CommentDelivery): ConversationNode {
  const { failed_deliveries: held = [], ...rest } = node;
  if (!held.some((row) => row.target === answer.target)) return node;
  const failed = failedMentions(withAnswer(held, answer));
  return failed.length === 0 ? rest : { ...rest, failed_deliveries: failed };
}

export function TreeMentionFailures({
  attempts,
  issueKey,
  row,
}: {
  readonly attempts: readonly CommentDelivery[];
  readonly issueKey: string;
  readonly row: TreeRow;
}): ReactNode {
  const queryClient = useQueryClient();
  const post = useMemo(() => ({ body: row.text, body_tree: row.tree }), [row.text, row.tree]);
  return (
    <MentionFailures
      attempts={attempts}
      fit="line"
      onAnswer={(answer) => {
        if (answer !== null) {
          const patch = (node: ConversationNode) => withRetried(node, answer);
          patchRead(queryClient, issueKey, new Map([[nodeAddress(row.node), patch]]));
        }
        void queryClient.invalidateQueries({ queryKey: conversationTreeKey(issueKey) });
      }}
      post={post}
      thread={NO_ANSWERS}
    />
  );
}
