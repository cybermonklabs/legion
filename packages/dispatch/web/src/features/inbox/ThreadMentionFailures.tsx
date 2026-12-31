import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { CommentDelivery, CommentWithTrees } from "../../api/types";
import { CommentDeliveryList, useMentionRetry } from "../conversation/CommentDeliveryList";
import { commentDeliveries } from "../conversation/conversation-model";
import { failedMentions, withAnswer } from "../conversation/delivery";
import { useAgentText } from "../refs/AgentName";
import { postDeletion } from "../refs/post-marks";
import { commentQuery } from "../refs/reference-target";

function answered<Post extends Pick<CommentWithTrees, "id" | "deliveries">>(
  post: Post,
  answer: CommentDelivery
): Post {
  return post.id === answer.comment_id
    ? { ...post, deliveries: withAnswer(post.deliveries ?? [], answer) }
    : post;
}

export function ThreadMentionFailures({
  comment,
  threadId,
}: {
  readonly comment: CommentWithTrees;
  readonly threadId: string;
}): ReactNode {
  const queryClient = useQueryClient();
  const agentText = useAgentText(comment);
  const retry = useMentionRetry(agentText, (answer) => {
    const { queryKey } = commentQuery(threadId);
    if (answer !== null) {
      queryClient.setQueryData(queryKey, (read) =>
        read === undefined
          ? read
          : {
              ...read,
              comment: answered(read.comment, answer),
              replies: read.replies?.map((reply) => answered(reply, answer)) ?? read.replies,
            }
      );
    }
    void queryClient.invalidateQueries({ queryKey });
  });
  const failed = commentDeliveries(failedMentions(comment.deliveries ?? []));
  return failed.length === 0 ? null : (
    <CommentDeliveryList
      comment={comment}
      deleted={postDeletion(comment)}
      deliveries={failed}
      onRetry={retry.press}
      retrying={retry.retrying}
    />
  );
}
