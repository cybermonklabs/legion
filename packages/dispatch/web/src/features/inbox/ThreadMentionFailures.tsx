import type { CommentDelivery, CommentWithTrees } from "@legion/contracts";
import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { AgentCommentRow } from "../../api/read-shapes";
import { failedMentions, withAnswer } from "../conversation/delivery";
import { MentionFailures } from "../conversation/MentionFailures";
import { postDeletion } from "../refs/post-marks";

interface MentionPlace {
  readonly attempts?: readonly CommentDelivery[];
  readonly fit?: "whole" | "line";
  readonly reads: readonly QueryKey[];
  readonly thread: readonly CommentWithTrees[];
}

interface ThreadsRead {
  readonly comment?: CommentWithTrees;
  readonly pages?: readonly ThreadsRead[];
  readonly replies?: readonly CommentWithTrees[] | null;
  readonly thread?: ThreadsRead;
  readonly threads?: readonly ThreadsRead[] | null;
}

function answeredPost<Post extends CommentWithTrees>(post: Post, answer: CommentDelivery): Post {
  return post.id === answer.comment_id
    ? { ...post, deliveries: withAnswer(post.deliveries ?? [], answer) }
    : post;
}

function answeredRow(row: AgentCommentRow, answer: CommentDelivery): AgentCommentRow {
  const root = answeredPost(row, answer);
  return { ...root, replies: root.replies?.map((reply) => answeredPost(reply, answer)) ?? null };
}

function answeredRead(read: ThreadsRead, answer: CommentDelivery): ThreadsRead {
  const inside = (one: ThreadsRead) => answeredRead(one, answer);
  const answered = (post: CommentWithTrees) => answeredPost(post, answer);
  return {
    ...read,
    ...(read.comment === undefined ? {} : { comment: answered(read.comment) }),
    ...(read.pages === undefined ? {} : { pages: read.pages.map(inside) }),
    ...(read.replies == null ? {} : { replies: read.replies.map(answered) }),
    ...(read.thread === undefined ? {} : { thread: inside(read.thread) }),
    ...(read.threads == null ? {} : { threads: read.threads.map(inside) }),
  };
}

function ThreadMentionFailures({
  attempts,
  comment,
  fit,
  reads,
  thread,
}: MentionPlace & {
  readonly attempts: readonly CommentDelivery[];
  readonly comment: CommentWithTrees;
}): ReactNode {
  const queryClient = useQueryClient();
  return (
    <MentionFailures
      attempts={attempts}
      fit={fit}
      onAnswer={(answer) => {
        for (const queryKey of reads) {
          if (answer !== null) {
            queryClient.setQueriesData<ThreadsRead | AgentCommentRow[]>({ queryKey }, (read) => {
              if (read === undefined) return read;
              return Array.isArray(read)
                ? read.map((row) => answeredRow(row, answer))
                : answeredRead(read, answer);
            });
          }
          void queryClient.invalidateQueries({ queryKey });
        }
      }}
      post={comment}
      thread={thread}
    />
  );
}

export function threadMentionFailures(
  comment: CommentWithTrees,
  { attempts = comment.deliveries ?? [], ...place }: MentionPlace
): ReactNode {
  return postDeletion(comment) !== null || failedMentions(attempts).length === 0 ? null : (
    <ThreadMentionFailures attempts={attempts} comment={comment} {...place} />
  );
}
