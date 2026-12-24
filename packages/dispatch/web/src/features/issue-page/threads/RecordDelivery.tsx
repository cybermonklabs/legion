import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../../api/client";
import type { Actor, CommentWithTrees, MessageWithTrees } from "../../../api/types";
import { deliveryAttempts } from "../../agents/attempts";
import { CommentDeliveryList, recipientOf } from "../../conversation/ConversationCards";
import {
  type CommentDeliveryAttempt,
  commentDeliveries,
} from "../../conversation/conversation-model";
import { MODE_LABELS, resendable } from "../../conversation/delivery";
import { DeliveryRetry, DeliveryStatus } from "../../conversation/TargetedMessageCard";
import { type AgentPart, useAgentText } from "../../refs/AgentName";
import { postDeletion } from "../../refs/post-marks";
import { useKeyedWrite } from "../../writes/useKeyedWrite";

export function CommentRecordDelivery({
  issueKey,
  post,
  threadId,
}: {
  readonly issueKey: string;
  readonly post: CommentWithTrees;
  readonly threadId: string;
}): ReactNode {
  const client = useQueryClient();
  const text = useAgentText(post);
  const retry = useKeyedWrite({
    label: ({ attempt, recipient }: { attempt: CommentDeliveryAttempt; recipient: AgentPart }) =>
      `Delivery of the comment to ${text.part(recipient)} again, as ${MODE_LABELS[attempt.delivery]}`,
    method: "POST",
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["comment", threadId] }),
        client.invalidateQueries({ queryKey: ["ask", threadId] }),
        client.invalidateQueries({ queryKey: ["comments", issueKey] }),
        client.invalidateQueries({ queryKey: ["asks", issueKey] }),
      ]);
    },
    write: ({ attempt }, bounds) =>
      api.createCommentDelivery(post.id, attempt.target, attempt.delivery, bounds),
  });
  return (
    <>
      <CommentDeliveryList
        comment={post}
        deleted={postDeletion(post)}
        deliveries={commentDeliveries(post.deliveries ?? [])}
        onRetry={(attempt, recipient) => retry.mutate({ attempt, recipient })}
        retrying={retry.isPending}
      />
      {retry.isError ? <p role="alert">{retry.error.message}</p> : null}
    </>
  );
}

export function MessageRecordDelivery({
  answeredBy,
  issueKey,
  post,
  target,
}: {
  readonly answeredBy: Actor | undefined;
  readonly issueKey: string;
  readonly post: MessageWithTrees;
  readonly target: string | null;
}): ReactNode {
  const client = useQueryClient();
  const text = useAgentText(post, target);
  const recipient = recipientOf(post.deliveries ?? [], target);
  const attempts = deliveryAttempts(post.deliveries ?? [], recipient, target);
  const retry = useKeyedWrite({
    label: (mode: keyof typeof MODE_LABELS) =>
      `Delivery to ${text.part(recipient)} again, as ${MODE_LABELS[mode]}`,
    method: "POST",
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["issue-messages", issueKey] }),
        client.invalidateQueries({ queryKey: ["issue-message", issueKey] }),
      ]);
    },
    write: (mode, bounds) => api.createMessageDelivery(post.id, mode, bounds),
  });
  const retryRow = answeredBy === undefined && resendable(postDeletion(post));
  return (
    <>
      <DeliveryStatus
        answeredBy={answeredBy}
        deliveries={attempts}
        retryRow={retryRow}
        targetName={recipient}
      />
      {retryRow ? (
        <DeliveryRetry
          capabilities={{ tabTarget: target }}
          latest={attempts.at(-1)}
          onRetry={retry.mutate}
          retrying={retry.isPending}
          targetName={recipient}
        />
      ) : null}
      {retry.isError ? <p role="alert">{retry.error.message}</p> : null}
    </>
  );
}
