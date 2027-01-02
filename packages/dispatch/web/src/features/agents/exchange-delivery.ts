import type { CommentDelivery, MyReplyRow } from "@legion/contracts";
import type { AgentComment, AgentCommentRow } from "../../api/read-shapes";
import { type ComposerOwner, threadWith } from "../conversation/composer-model";
import { attemptsToSession } from "../conversation/delivery";
import { buildIssuePath } from "../refs/page-routes";
import type { AgentReply } from "./AgentMessageComposer";

export function rowPosts(row: AgentCommentRow): readonly AgentComment[] {
  return [row, ...(row.replies ?? [])];
}

export function answeredId(post: Pick<AgentComment, "answers" | "reply_to">): string | null {
  return post.answers ?? post.reply_to;
}

export function retryTargetOf(
  deliveries: readonly CommentDelivery[] | null | undefined,
  sessionId: string
): string {
  return attemptsToSession(deliveries, sessionId).at(-1)?.target ?? `session:${sessionId}`;
}

export interface PostDocument {
  readonly id: string;
  readonly project: string;
}

export function replyOwnerOf(
  sessionId: string,
  post: Pick<AgentComment, "artifact_id" | "issue_key">,
  document: PostDocument | undefined
): ComposerOwner | undefined {
  if (post.issue_key !== null) return { issueKey: post.issue_key, kind: "issue" };
  if (post.artifact_id !== null) {
    return document === undefined
      ? undefined
      : { artifactId: document.id, kind: "artifact", project: document.project };
  }
  return { kind: "session", sessionId };
}

export function agentReplyTo(
  agent: { readonly session_id: string },
  row: AgentCommentRow,
  node: AgentComment,
  document?: PostDocument
): AgentReply | undefined {
  const owner = replyOwnerOf(agent.session_id, row, document);
  if (owner === undefined) return undefined;
  return {
    owner,
    target: {
      actor: node.author,
      excerpt: node.body,
      excerptTree: node.body_tree,
      id: node.id,
      parentKind: "comment",
      questionDocument: node.question_document,
      thread: threadWith(`session:${agent.session_id}`, rowPosts(row)),
      ...(node.issue_key === null
        ? {}
        : { to: buildIssuePath({ id: node.id, key: node.issue_key, kind: "comment" }) }),
    },
  };
}

export function unreadAgentReplyTo(
  agent: { readonly session_id: string },
  reply: MyReplyRow["reply"]
): AgentReply {
  return {
    owner: { kind: "session", sessionId: agent.session_id },
    target: {
      actor: reply.author,
      excerpt: reply.first_line,
      ...(reply.first_line_tree === undefined ? {} : { excerptTree: reply.first_line_tree }),
      id: reply.id,
      parentKind: "comment",
      questionDocument: reply.question_document ?? null,
      thread: threadWith(`session:${agent.session_id}`, []),
    },
  };
}
