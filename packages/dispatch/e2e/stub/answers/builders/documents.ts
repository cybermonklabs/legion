/** Builders for the reads of a project's documents and an issue's documents: the lists, one
 *  project document by its slug and its summary, a document's own asks, comments and
 *  subscribers, and an issue's reference closure. */
import { defineBuilder, defineTextBuilder } from "../answer";

/** `GET /api/v1/projects/{key}/artifacts`: a project's documents, none by default. */
export const projectArtifacts = defineTextBuilder(
  {
    name: "projectArtifacts",
    route: "/api/v1/projects/{key}/artifacts",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/issues/{key}/artifacts`: an issue's documents, none by default. */
export const issueArtifacts = defineTextBuilder(
  {
    name: "issueArtifacts",
    route: "/api/v1/issues/{key}/artifacts",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/projects/{key}/artifacts/{slug}`: by default a project document at its first
 *  version. */
export const projectArtifact = defineTextBuilder(
  {
    name: "projectArtifact",
    route: "/api/v1/projects/{key}/artifacts/{slug}",
    method: "GET",
    status: 200,
  },
  {
    id: "00000000-0000-4000-8000-000000000501",
    issue_key: null,
    project: "CORE",
    session_id: null,
    ref_key: "CORE/design-notes",
    slug: "design-notes",
    name: "Design notes",
    kind: "doc",
    primary: false,
    created_by: { kind: "user", id: "alice", proven: true },
    created_at: "2026-01-01T00:00:00Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [{ kind: "user", id: "alice", proven: true }],
        created_at: "2026-01-01T00:00:00Z",
        size: 0,
      },
    ],
    approval: { state: "draft", latest_version: 1, carries_version: null },
  }
);

/** `GET /api/v1/projects/{key}/artifacts/{slug}/summary`: what a reference to a project document
 *  shows. */
export const projectArtifactSummary = defineBuilder(
  {
    name: "projectArtifactSummary",
    route: "/api/v1/projects/{key}/artifacts/{slug}/summary",
    method: "GET",
    status: 200,
  },
  {
    id: "00000000-0000-4000-8000-000000000501",
    project: "CORE",
    slug: "design-notes",
    name: "Design notes",
    kind: "doc",
    latest_version: 1,
  }
);

/** `GET /api/v1/artifacts/{id}/asks`: a document's asks, none by default. */
export const artifactAsks = defineTextBuilder(
  {
    name: "artifactAsks",
    route: "/api/v1/artifacts/{id}/asks",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/artifacts/{id}/comments`: a document's comments, none by default. */
export const artifactComments = defineTextBuilder(
  {
    name: "artifactComments",
    route: "/api/v1/artifacts/{id}/comments",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/artifacts/{id}/subscribers`: a document's subscribers, none by default. */
export const artifactSubscribers = defineBuilder(
  {
    name: "artifactSubscribers",
    route: "/api/v1/artifacts/{id}/subscribers",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/issues/{key}/references`: the documents an issue's own texts reach, one hop out,
 *  none by default. */
export const issueReferences = defineTextBuilder(
  {
    name: "issueReferences",
    route: "/api/v1/issues/{key}/references",
    method: "GET",
    status: 200,
  },
  {
    members: [],
    truncated: false,
    links: [],
    linked_from: [],
  }
);
