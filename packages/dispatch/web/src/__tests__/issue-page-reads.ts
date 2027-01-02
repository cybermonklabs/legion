import type {
  Artifact,
  ArtifactText,
  GraphReferences,
  IssueCoverage,
  IssueReferences,
} from "@legion/contracts";
import { http } from "msw";
import { documentReadHandler } from "./document-rows";
import { type GraphNode, graphNode } from "./graph-fixture";
import { answerRequests } from "./network";
import { artifactRecordHandler, decisionsAndReadMarkHandlers } from "./proof-document";

export function answerIssuePageReads(
  recordOf: (id: string) => Artifact | undefined,
  resolve?: (reference: string) => GraphNode | undefined
): void {
  answerRequests(
    http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([])),
    http.get("/api/v1/issues/:key/coverage", ({ params }) =>
      Response.json({
        gaps: [],
        has_plan: false,
        issue: String(params.key),
        requirements: [],
        spec_artifact_id: "",
      } satisfies IssueCoverage)
    ),
    http.get("/api/v1/issues/:key/artifacts", () => Response.json([])),
    http.get("/api/v1/issues/:key/references", () =>
      Response.json({
        linked_from: [],
        links: [],
        members: [],
        truncated: false,
      } satisfies IssueReferences)
    ),
    http.get("/api/v1/references", ({ request }) => {
      const to = new URL(request.url).searchParams.get("to") ?? "";
      return Response.json({
        edges: [],
        node: resolve?.(to) ?? graphNode({ id: to, kind: "artifact" }),
      } satisfies GraphReferences);
    }),
    documentReadHandler(recordOf),
    http.get("/api/v1/artifacts/:id/text", () =>
      Response.json({
        markdown: "",
        token: "sha256:empty",
        version: null,
        unsettled: true,
      } satisfies ArtifactText)
    ),
    artifactRecordHandler(recordOf),
    ...decisionsAndReadMarkHandlers()
  );
}
