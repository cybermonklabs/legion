/**
 * Answers of the issue routes: each a builder of its route's answer from overrides of a default
 * value, CORE-1 as a project's first open issue answers, which `fake-server.test.ts` holds to the
 * route's contract.
 */

import { answerBuilder } from "../fake-server";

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
