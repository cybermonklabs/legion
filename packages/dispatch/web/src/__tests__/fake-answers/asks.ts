/**
 * Answers of the ask routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** `GET /api/v2/asks`: the Inbox's page of the open asks the viewer can see, none by default,
 *  with its counts of what they wait on and the instant it was read at; a test lists its asks in
 *  `items` and counts them in `total`, `count` and the two waiting counts. */
export const asksPage = answerBuilder("get", "/api/v2/asks", {
  ...emptyPage,
  as_of: "2026-09-01T00:00:00Z",
  count: 0,
  waiting_on_agent: 0,
  waiting_on_human: 0,
});
/** The members every answer of the question asked on CORE-1 holds: an open question of alice's,
 *  with no answer, anchor or reply. */
const ask1 = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_id: null,
  created_at: "2026-10-01T00:00:00Z",
  document: null,
  edited_at: null,
  id: "ask-1",
  issue: null,
  issue_key: "CORE-1",
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: null,
  priority: null,
  question: "Which release path?",
  ref: "dispatch://CORE-1/ask/ask-1",
  state: "open",
  urgency: "med",
} as const;

/** `PUT /api/v2/asks/{id}/state`: an ask whose state a write moved, answered by default. */
export const answeredAsk = answerBuilder("put", "/api/v2/asks/{id}/state", {
  ...ask1,
  state: "answered",
});

/** `POST /api/v2/issues/{key}/asks` at 201: the question a post made on CORE-1, open. */
export const postedAsk = answerBuilder("post", "/api/v2/issues/{key}/asks", ask1);

/** `POST /api/v2/artifacts/{id}/asks` at 201: the question a post made on a document, open. */
export const postedArtifactAsk = answerBuilder("post", "/api/v2/artifacts/{id}/asks", {
  ...ask1,
  artifact_id: "artifact-1",
  issue_key: null,
  ref: "dispatch://artifact/artifact-1/ask/ask-1",
});
