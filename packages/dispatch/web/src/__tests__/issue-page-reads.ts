import { http } from "msw";

import type { ArtifactText, ArtifactV2, ArtifactVersionText, IssueCoverage } from "../api/types";
import type { WholeList } from "../api/whole-list";
import { referencesRead } from "../features/refs/reference-fixture";
import { type GraphNode, graphNode } from "./graph-fixture";
import { answerRequests, emptyPage } from "./network";
import { artifactRecordHandler, decisionsAndReadMarkHandlers } from "./proof-document";

/**
 * The reads the issue page's own panels make: the header's component line, the Spec tab's
 * requirements, the Artifacts tab's lists, the issue's references, and each document's own
 * record, text, blocks and versions, with the decisions and read marks
 * `decisionsAndReadMarkHandlers` answers. Each is answered with the API's empty shape, so a
 * panel renders its loaded-empty state rather than its error state. A test that asserts one of
 * these spies the `api` method that fetches it (`spyOn(api, "getArtifactText")`) and never
 * reaches these handlers.
 *
 * `recordOf` finds each document's own record (`artifactRecordHandler`). `resolve` names the node
 * `GET /api/v2/references` answers for a reference the row resolves itself, such as a link that
 * writes an id short; every other reference is answered as an artifact of its own id.
 */
export function answerIssuePageReads(
  recordOf: (id: string) => ArtifactV2 | undefined,
  resolve?: (reference: string) => GraphNode | undefined
): void {
  answerRequests(
    http.get("/api/v2/projects/:key/architecture-sources", () => Response.json(emptyPage)),
    http.get("/api/v2/issues/:key/coverage", ({ params }) =>
      Response.json({
        gaps: [],
        has_plan: false,
        issue: String(params.key),
        requirements: [],
        spec_artifact_id: "",
      } satisfies IssueCoverage)
    ),
    http.get("/api/v2/issues/:key/artifacts", () => Response.json(emptyPage)),
    http.get("/api/v2/issues/:key/references", () =>
      Response.json(emptyPage satisfies WholeList<"/api/v2/issues/{key}/references">)
    ),
    http.get("/api/v2/references", ({ request }) => {
      const to = new URL(request.url).searchParams.get("to") ?? "";
      return Response.json(
        referencesRead(resolve?.(to) ?? graphNode({ id: to, kind: "artifact" }))
      );
    }),
    // A document's live text (`include=text`) as a document with no version answers it; every
    // other read of the record falls through to the record handler below.
    http.get("/api/v2/artifacts/:id", ({ params, request }) => {
      const include = new URL(request.url).searchParams
        .getAll("include")
        .flatMap((value) => value.split(","));
      const document = recordOf(String(params.id));
      if (!include.includes("text") || document === undefined) return undefined;
      return Response.json({
        ...document,
        markdown: "",
        token: "sha256:empty",
        unsettled: true,
      } satisfies ArtifactText);
    }),
    // A document's versions as a document holding none; a test whose document holds some
    // answers them itself.
    http.get("/api/v2/artifacts/:id/versions", () => Response.json(emptyPage)),
    http.get("/api/v2/artifacts/:id/versions/:number", ({ params }) =>
      Response.json({
        authors: [],
        created_at: "2026-09-09T00:00:00Z",
        markdown: "",
        named: false,
        number: Number(params.number),
        summary: null,
      } satisfies ArtifactVersionText)
    ),
    artifactRecordHandler(recordOf),
    ...decisionsAndReadMarkHandlers()
  );
}
