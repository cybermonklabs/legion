import type {
  Artifact,
  ArtifactText,
  ArtifactVersionText,
  GraphReferences,
  IssueCheckResults,
  IssueCoverage,
  IssueReferences,
} from "@legion/contracts";
import type { IssueTimeline } from "@legion/contracts/dispatch-api-v2";
import { http, type RequestHandler } from "msw";
import { documentReadHandler } from "./document-rows";
import { type GraphNode, graphNode } from "./graph-fixture";
import { answerRequests } from "./network";
import { artifactRecordHandler, decisionsAndReadMarkHandlers } from "./proof-document";

export function emptyTimelineHandler(): RequestHandler {
  return http.get("/api/v2/issues/:key", ({ params, request }) => {
    const include = new URL(request.url).searchParams
      .getAll("include")
      .flatMap((value) => value.split(","));
    if (!include.includes("timeline")) return undefined;
    return Response.json({
      timeline: {
        as_of: "2026-09-09T00:00:00Z",
        child_issues: [],
        closed_at: null,
        due_date: null,
        estimate_ratio: null,
        folded_agent_spans: [],
        folded_outside_writes: [],
        issue_key: String(params.key),
        omitted_child_issues: 0,
        omitted_folded_agent_spans: 0,
        omitted_folded_outside_writes: 0,
        omitted_outside_writes: 0,
        omitted_tasks: 0,
        outputs: [],
        outside_writes: [],
        tasks: [],
      } satisfies IssueTimeline,
    });
  });
}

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
    http.get("/api/v1/issues/:key/results", ({ params }) =>
      Response.json({
        checks: [],
        issue: String(params.key),
        verification_artifact_id: "",
      } satisfies IssueCheckResults)
    ),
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
    emptyTimelineHandler(),
    documentReadHandler(recordOf),
    http.get("/api/v1/artifacts/:id/text", () =>
      Response.json({
        markdown: "",
        token: "sha256:empty",
        version: null,
        unsettled: true,
      } satisfies ArtifactText)
    ),
    http.get("/api/v1/artifacts/:id/versions/:version", ({ params }) =>
      Response.json({
        authors: [],
        created_at: "2026-09-09T00:00:00Z",
        markdown: "",
        named: false,
        number: Number(params.version),
        summary: null,
      } satisfies ArtifactVersionText)
    ),
    artifactRecordHandler(recordOf),
    ...decisionsAndReadMarkHandlers()
  );
}
