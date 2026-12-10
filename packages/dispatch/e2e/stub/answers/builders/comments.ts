/** Builders for issue comment reads and writes. */
import { defineBuilder, defineTextBuilder } from "../answer";
import { textWithTree } from "../trees";

export const issueComments = defineTextBuilder(
  {
    name: "issueComments",
    route: "/api/v1/issues/{key}/comments",
    method: "GET",
    status: 200,
  },
  []
);

/** The same route read in activity order (`?order=activity`): a page of threads, each a root
 *  comment with its replies (`api/thread_pages.go`, `readCommentThreadPage`), by default an issue
 *  with none. `deriveCommentThreadPage` (`get-entry.ts`) builds it from an `issueComments` list. */
export const issueCommentThreads = defineBuilder(
  {
    name: "issueCommentThreads",
    route: "/api/v1/issues/{key}/comments",
    method: "GET",
    status: 200,
  },
  { threads: [], before: null, remaining: 0 }
);

/** `GET /api/v1/comments/{id}`: one comment with its replies, by default a reader's unanchored
 *  comment with none. */
export const commentThread = defineTextBuilder(
  {
    name: "commentThread",
    route: "/api/v1/comments/{id}",
    method: "GET",
    status: 200,
  },
  {
    comment: {
      id: "00000000-0000-4000-8000-000000000101",
      issue_key: "CORE-1",
      artifact_id: null,
      author: { kind: "user", id: "alice", proven: true },
      ...textWithTree("body", "readback-comment-body"),
      anchor: null,
      reply_to: null,
      answers: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
      suggestion: null,
      created_at: "2026-01-01T00:00:00Z",
      mentions: [],
      deliveries: [],
      reply_block: null,
    },
    replies: [],
  }
);

export const createIssueComment = defineTextBuilder(
  {
    name: "createIssueComment",
    route: "/api/v1/issues/{key}/comments",
    method: "POST",
    status: 201,
  },
  {
    id: "00000000-0000-4000-8000-000000000101",
    issue_key: "CORE-1",
    artifact_id: null,
    author: { kind: "user", id: "alice", proven: true },
    ...textWithTree("body", "readback-comment-body"),
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: "2026-01-01T00:00:00Z",
    mentions: [],
    deliveries: [],
    reply_block: null,
  }
);

export const createIssueCommentBadRequest = defineBuilder(
  {
    name: "createIssueCommentBadRequest",
    route: "/api/v1/issues/{key}/comments",
    method: "POST",
    status: 400,
  },
  {
    code: "INVALID_COMMENT",
    error: "comment body is required",
  }
);
