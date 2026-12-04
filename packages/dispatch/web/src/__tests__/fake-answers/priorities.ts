/**
 * Answers of the priority routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";

/** `PATCH /api/v2/priorities/{id}`: a priority after a field's write landed. */
export const patchedPriority = answerBuilder("patch", "/api/v2/priorities/{id}", {
  description: "",
  id: "rocq-lean",
  made_at: "2026-10-01T00:00:00Z",
  made_by: { id: "alice", kind: "user" },
  owner: "alice",
  rank: "U",
  state: "live",
  title: "Old name",
});
