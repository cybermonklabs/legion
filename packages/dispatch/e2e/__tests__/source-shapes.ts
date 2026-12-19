/** The shapes of production's links that the Go case `TestReferencedBySourceKeysAreTheDrawnGroups`
 *  and the dashboard's `referenced-by-source-keys.test.ts` read too
 *  (`refs/testdata/referenced-by-source-shapes.json`, read where it is, scrubbed as production's
 *  fixtures are), and the answer `GET /api/v1/references?to=dispatch://ACME-481` gives of them:
 *  every shape and the two edges of the one source, newest first. The reading's and the seeder's
 *  tests read them alike. */
import { readFileSync } from "node:fs";

import type { GraphEdge } from "../../web/src/api/types";
import { newestTimeFirst } from "../../web/src/lib/timestamps";

interface SourceShapes {
  readonly shapes: readonly { readonly edge: GraphEdge }[];
  readonly same_source: Readonly<Record<string, GraphEdge>>;
}

const shapes = JSON.parse(
  readFileSync(
    new URL(
      "../../../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json",
      import.meta.url
    ),
    "utf8"
  )
) as SourceShapes;

/** The issue the shapes point at. */
export const SHAPES_ISSUE = "ACME-481";

/** The issue's edges, newest first. */
export const SHAPE_EDGES: readonly GraphEdge[] = [
  ...shapes.shapes.map((shape) => shape.edge),
  ...Object.values(shapes.same_source),
].sort((a, b) => newestTimeFirst(a.created_at, b.created_at));

/** `GET /api/v1/references`' answer for the issue. */
export const SHAPES_ANSWER = {
  edges: SHAPE_EDGES,
  node: { id: SHAPES_ISSUE, kind: "issue", ref: `dispatch://${SHAPES_ISSUE}` },
};
