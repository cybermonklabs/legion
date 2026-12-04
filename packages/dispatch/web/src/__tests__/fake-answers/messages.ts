/**
 * Answers of the message routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";

/** The members every answer of alice's message holds: no reply to another message, no target and
 *  no delivery. */
const message1 = {
  author: { id: "alice", kind: "user" },
  body: "Status please",
  broadcast_id: null,
  created_at: "2026-10-01T00:00:00Z",
  deleted_at: null,
  deleted_by: null,
  deliveries: null,
  edited_at: null,
  id: "message-1",
  in_reply_to: null,
  issue_key: "CORE-1",
  reply_block: null,
  target: null,
} as const;

/** `POST /api/v2/issues/{key}/messages` at 201: the message a post on CORE-1 made. */
export const postedIssueMessage = answerBuilder("post", "/api/v2/issues/{key}/messages", message1);

/** `POST /api/v2/agents/{session_id}/messages` at 201: the message a person sent the planner's
 *  session, on no issue. */
export const postedAgentMessage = answerBuilder("post", "/api/v2/agents/{session_id}/messages", {
  ...message1,
  issue_key: null,
  target: "session:planner-session",
});

/** `GET /api/v2/messages/{id}`: alice's message on CORE-1, with no reply. */
export const messageRead = answerBuilder("get", "/api/v2/messages/{id}", {
  ...message1,
  replies: [],
});
