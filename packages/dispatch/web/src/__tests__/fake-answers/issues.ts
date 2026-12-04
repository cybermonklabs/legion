/**
 * Answers of the issue routes: each a builder of its route's answer from overrides of a default
 * value, CORE-1 as a project's first open issue answers, which `fake-server.test.ts` holds to the
 * route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** The members every answer of CORE-1 holds. */
const core1 = {
  advances: null,
  advances_revision: 0,
  assignee: "alice",
  blocked_by: null,
  claim: null,
  closed_at: null,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  due_date: null,
  external_links: null,
  key: "CORE-1",
  labels: null,
  last_seq: 1,
  number: 1,
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  status: "open",
  title: "Ship the widgets",
  updated_at: "2026-10-01T00:00:00Z",
  verification_artifact_id: "",
};

/** `GET /api/v2/issues/{key}`: the issue's own read, with nothing included. */
export const issue = answerBuilder("get", "/api/v2/issues/{key}", core1);

/** `POST /api/v2/issues` at 201: the issue a create made. */
export const createdIssue = answerBuilder("post", "/api/v2/issues", core1);

/** `PATCH /api/v2/issues/{key}`: the issue a field's write left. */
export const patchedIssue = answerBuilder("patch", "/api/v2/issues/{key}", core1);

/** `GET /api/v2/issues/{key}/coverage`: an issue with no plan, whose spec states nothing. */
export const issueCoverage = answerBuilder("get", "/api/v2/issues/{key}/coverage", {
  gaps: [],
  has_plan: false,
  issue: "CORE-1",
  requirements: [],
  spec_artifact_id: "",
});

/** `GET /api/v2/issues/{key}/decisions`: an issue with no decisions document, no decision and no
 *  open question. */
export const issueDecisions = answerBuilder("get", "/api/v2/issues/{key}/decisions", {
  ...emptyPage,
  document: null,
  open_questions: [],
});

/** `GET /api/v2/issues/{key}/checks`: an issue with no Verification document and no check. */
export const issueChecks = answerBuilder("get", "/api/v2/issues/{key}/checks", {
  ...emptyPage,
  issue: "CORE-1",
  verification_artifact_id: "",
});
/** `GET /api/v2/issues/{key}/comments`: one comment on CORE-1, paged at the route's default of
 *  50. */
export const commentsPage = answerBuilder("get", "/api/v2/issues/{key}/comments", {
  ...emptyPage,
  items: [
    {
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
      id: "comment-0",
      issue_key: "CORE-1",
      mentions: null,
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
  ],
  total: 1,
});
