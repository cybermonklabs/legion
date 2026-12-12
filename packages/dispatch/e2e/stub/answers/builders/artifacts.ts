/** Builders for documents: an artifact, its blocks and its text, and the reader's read mark. */
import { ONE_PIXEL_PNG } from "../../../one-pixel-png";
import { defineBuilder, defineBytesBuilder, defineTextBuilder } from "../answer";
import { emptyTextField } from "../trees";

/** `GET /api/v1/artifacts/{id}`: by default an issue's empty spec at its first version. */
export const artifact = defineTextBuilder(
  {
    name: "artifact",
    route: "/api/v1/artifacts/{id}",
    method: "GET",
    status: 200,
  },
  {
    id: "00000000-0000-4000-8000-000000000201",
    issue_key: "CORE-1",
    project: "CORE",
    session_id: null,
    ref_key: "CORE-1/spec",
    slug: "spec",
    name: "spec.md",
    kind: "doc",
    primary: true,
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

/** An agent's artifact, addressed by the session and slug rather than its artifact id. */
export const agentArtifact = defineTextBuilder(
  {
    name: "agentArtifact",
    route: "/api/v1/agents/{session_id}/artifacts/{slug}",
    method: "GET",
    status: 200,
  },
  artifact().body
);

/** A picture's version download: the PNG the harness uploads through `uploadAgentPicture`.
 *  Its bytes, not a JSON description of them, are compared with the server's download. */
export const artifactPictureVersion = defineBytesBuilder(
  {
    name: "artifactPictureVersion",
    route: "/api/v1/artifacts/{id}/versions/{number}",
    method: "GET",
    status: 200,
  },
  { contentType: "image/png", base64: ONE_PIXEL_PNG }
);

export const artifactBlocks = defineBuilder(
  {
    name: "artifactBlocks",
    route: "/api/v1/artifacts/{id}/blocks",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/artifacts/{id}/text`: by default an empty text, which carries no tree. */
export const artifactText = defineTextBuilder(
  {
    name: "artifactText",
    route: "/api/v1/artifacts/{id}/text",
    method: "GET",
    status: 200,
  },
  {
    ...emptyTextField("markdown"),
    token: "sha256:925349f76e707d50c17e6ce368d14aa56c35b196bf975fc0dc26bd29ac969bcb",
    unsettled: false,
    version: 1,
  }
);

/** `GET /api/v1/artifacts/{id}/versions/{number}`: a document's past version as JSON, by default
 *  an empty first version, which carries no tree. */
export const artifactVersion = defineTextBuilder(
  {
    name: "artifactVersion",
    route: "/api/v1/artifacts/{id}/versions/{number}",
    method: "GET",
    status: 200,
  },
  {
    ...emptyTextField("markdown"),
    number: 1,
    named: false,
    summary: null,
    authors: [{ kind: "user", id: "alice", proven: true }],
    created_at: "2026-01-01T00:00:00Z",
    size: 0,
  }
);

/** The reader's last read version of a document: by default none read. */
export const meDocumentRead = defineBuilder(
  {
    name: "meDocumentRead",
    route: "/api/v1/me/documents/{id}/read",
    method: "GET",
    status: 200,
  },
  {
    artifact_id: "00000000-0000-4000-8000-000000000201",
    version: null,
    read_at: null,
  }
);

export const putMeDocumentRead = defineBuilder(
  {
    name: "putMeDocumentRead",
    route: "/api/v1/me/documents/{id}/read",
    method: "PUT",
    status: 200,
  },
  {
    artifact_id: "00000000-0000-4000-8000-000000000001",
    version: 1,
    read_at: "2026-01-01T00:00:00Z",
  }
);
