import { readFileSync } from "node:fs";

import type { GraphEdge } from "../web/src/api/types";
import { newestTimeFirst } from "../web/src/lib/timestamps";

interface SourceShapes {
  readonly shapes: readonly { readonly edge: GraphEdge }[];
  readonly same_source: Readonly<Record<string, GraphEdge>>;
}

const shapes = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json",
      import.meta.url
    ),
    "utf8"
  )
) as SourceShapes;

export const SHAPES_ISSUE = "ACME-481";

export const SHAPE_EDGES: readonly GraphEdge[] = [
  ...shapes.shapes.map((shape) => shape.edge),
  ...Object.values(shapes.same_source),
].sort((a, b) => newestTimeFirst(a.created_at, b.created_at));

export const SHAPES_ANSWER = {
  edges: SHAPE_EDGES,
  node: { id: SHAPES_ISSUE, kind: "issue", ref: `dispatch://${SHAPES_ISSUE}` },
};
