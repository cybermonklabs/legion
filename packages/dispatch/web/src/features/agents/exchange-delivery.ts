/**
 * How a session's conversation is read and answered: which attempts of a post a session's row
 * shows, and where a reply to a post of it goes.
 *
 * One rule, read by every surface that answers a post a session was sent - the Agents page's row,
 * and the Inbox's reading pane, where a reply to an Agent row must behave exactly as one sent from
 * that row.
 */

import type { AgentComment, AgentCommentRow, CommentDelivery } from "../../api/types";
import type { ComposerOwner } from "../conversation/composer-model";
import { buildIssuePath } from "../refs/page-routes";
import type { AgentReply } from "./AgentMessageComposer";

/** Every post of a session's conversation row, flat: its root and each reply under it. */
export function rowPosts(row: AgentCommentRow): readonly AgentComment[] {
  return [row, ...(row.replies ?? [])];
}

/** The post a post of a conversation answers: the one it names in `answers`, else the head of its
 *  thread (`reply_to`). */
export function answeredId(post: Pick<AgentComment, "answers" | "reply_to">): string | null {
  return post.answers ?? post.reply_to;
}

/** The attempts of a post that went to session `sessionId`: one aimed at it, or one that reached
 *  it, as an attempt to a role does. A post that mentions two sessions shows on each one's row
 *  only that session's attempts. */
export function attemptsToSession(
  deliveries: readonly CommentDelivery[] | null | undefined,
  sessionId: string
): readonly CommentDelivery[] {
  return (deliveries ?? []).filter(
    (attempt) => attempt.session_id === sessionId || attempt.target === `session:${sessionId}`
  );
}

/** The target a Retry of a post on session `sessionId`'s row names: the target of the latest
 *  attempt that went to it - a role mention's `role:<name>` among them, which the retry route
 *  takes - else the session itself. */
export function retryTargetOf(
  deliveries: readonly CommentDelivery[] | null | undefined,
  sessionId: string
): string {
  return attemptsToSession(deliveries, sessionId).at(-1)?.target ?? `session:${sessionId}`;
}

/** The document a post of a document is on, where the host has read it: what a reply to the post
 *  is posted under (its project) and what its link names (its slug). */
export interface PostDocument {
  readonly id: string;
  readonly project: string;
}

/** Where a reply to a post of a session's conversation is posted: the post's own issue or
 *  document, or the session's direct conversation for a post that has neither. Undefined for a
 *  post of a document the host has not read yet. */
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

/** What a reply to `node` in `row`'s conversation of session `agent` is addressed as: the quoted
 *  post, where it is posted (`replyOwnerOf`), and, for a post of an issue or a document, the
 *  session as the reply's one mention, which goes beside the draft (`ReplyTarget.thread`) in the
 *  mode a leading `/btw` or `/aside` picks, else steer. Undefined for a post of a document the host
 *  has not read yet. */
export function agentReplyTo(
  agent: { readonly session_id: string },
  row: Pick<AgentComment, "artifact_id" | "issue_key">,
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
      ...(owner.kind === "session"
        ? {}
        : { thread: { delivery: "steer" as const, target: `session:${agent.session_id}` } }),
      ...(node.issue_key === null
        ? {}
        : { to: buildIssuePath({ id: node.id, key: node.issue_key, kind: "comment" }) }),
    },
  };
}
