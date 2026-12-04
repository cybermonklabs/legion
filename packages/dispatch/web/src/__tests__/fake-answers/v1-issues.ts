/**
 * Answers of the `/api/v1` issue routes, which a write a build older than `/api/v2` kept still
 * goes to (`features/writes/write-store.ts`), which `fake-server.test.ts` holds to the `/api/v1`
 * document.
 */

import { namedV1Answer } from "../fake-server";

/** `PATCH /api/v1/issues/{key}` once a deployment has ended `/api/v1`: `410 API_V1_ENDED`, which
 *  the v1 document reads as its operation's `default`. */
export const apiV1Ended = namedV1Answer("patch", "/api/v1/issues/{key}", 410, {
  code: "API_V1_ENDED",
  error: "/api/v1 ended at 2026-11-20T00:00:00Z; GET /api/v2 lists every route",
});

/** `PATCH /api/v1/issues/{key}` at 200: CORE-1 set to done as `/api/v1` answered it, for a write
 *  an older build kept that still replays against `/api/v1`. */
export const v1PatchedIssue = namedV1Answer("patch", "/api/v1/issues/{key}", 200, {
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
  status: "done",
  title: "Ship the widgets",
  updated_at: "2026-10-01T00:00:00Z",
  verification_artifact_id: "",
});
