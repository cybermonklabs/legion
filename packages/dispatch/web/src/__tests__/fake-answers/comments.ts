/**
 * Answers of the comment routes: each a builder of its route's answer from overrides of a default
 * value, alice's comment on CORE-1, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";

/** The members every answer of alice's comment on CORE-1 holds: no anchor, no mention, no reply
 *  to another comment, and no delivery. */
const comment1 = {
  anchor: null,
  answers: null,
  artifact_id: null,
  ask_id: null,
  author: { id: "alice", kind: "user" },
  body: "Looks good.",
  created_at: "2026-10-01T00:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: null,
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  mentions: null,
  reply_block: null,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
} as const;

/** `POST /api/v2/issues/{key}/comments` at 201: the comment a post made. */
export const postedComment = answerBuilder("post", "/api/v2/issues/{key}/comments", comment1);

/** `POST /api/v2/artifacts/{id}/comments` at 201: the comment a post made on a document that
 *  belongs to no issue. */
export const postedArtifactComment = answerBuilder("post", "/api/v2/artifacts/{id}/comments", {
  ...comment1,
  artifact_id: "artifact-1",
  issue_key: null,
});

/** `PATCH /api/v2/comments/{id}`: the comment an edit's save left. */
export const editedComment = answerBuilder("patch", "/api/v2/comments/{id}", {
  ...comment1,
  edited_at: "2026-10-01T00:05:00Z",
});

/** `GET /api/v2/comments/{id}`: the comment with no reply; a test that reads its blocks
 *  (`include=blocks`) gives them in `blocks`. */
export const commentRead = answerBuilder("get", "/api/v2/comments/{id}", {
  ...comment1,
  replies: [],
});
