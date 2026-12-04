/**
 * Answers of the document routes: each a builder of its route's answer from overrides of a
 * default value, CORE-1's spec at its first version, which `fake-server.test.ts` holds to the
 * route's contract.
 */

import { answerBuilder } from "../fake-server";

/** CORE-1's spec, as every route that answers a document holds it. */
const spec = {
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  latest_version: 1,
  latest_version_at: "2026-10-01T00:00:00Z",
  latest_version_size: 24,
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "artifact:artifact-1",
  session_id: null,
  slug: "spec-md",
  unsettled: false,
  version_count: 1,
};

/** `GET /api/v2/artifacts/{id}`: the document's own read. */
export const artifact = answerBuilder("get", "/api/v2/artifacts/{id}", spec);

/** `POST /api/v2/issues/{key}/artifacts` at 201: the document an upload made, and its first
 *  version. */
export const uploadedArtifact = answerBuilder("post", "/api/v2/issues/{key}/artifacts", {
  artifact: spec,
  version: {
    authors: null,
    created_at: "2026-10-01T00:00:00Z",
    named: false,
    number: 1,
    summary: null,
  },
});
/** `POST /api/v2/projects/{key}/artifacts` at 201: a project document an upload made, and its
 *  first version. */
export const uploadedProjectArtifact = answerBuilder("post", "/api/v2/projects/{key}/artifacts", {
  artifact: { ...spec, issue_key: null },
  version: {
    authors: null,
    created_at: "2026-10-01T00:00:00Z",
    named: false,
    number: 1,
    summary: null,
  },
});
