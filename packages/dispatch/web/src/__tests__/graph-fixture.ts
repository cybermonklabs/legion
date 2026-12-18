import type { GraphEdge, GraphReferences } from "../api/types";
import {
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByPage,
} from "../features/refs/referenced-by-pages";
import { edgesBySource } from "../features/refs/referenced-by-sources";

/** One node of the reference graph, as `GET /api/v1/references` answers with it. */
export type GraphNode = GraphReferences["node"];

/**
 * A graph node with the fields the server writes on every one of them, and whatever the caller
 * names on top. Dispatch answers `made_at`, `made_by`, `changed_at` and `changed_by` with null on
 * a node nothing has made or changed - every node but a block of a document with a recorded
 * authorship - `parent`/`parent_version` with null on a node that is not part of another, and
 * `state` and `visibility` as the store holds them, `live` and `project` for every node nothing
 * has marked otherwise.
 */
export function graphNode(fields: Partial<GraphNode> & Pick<GraphNode, "id" | "kind">): GraphNode {
  return { ...graphNodeFields(), ...fields };
}

/**
 * The same eight fields on their own, for a fixture that builds the rest of its node inline:
 * spread this first and let the fixture's own fields win.
 */
export function graphNodeFields(): Pick<
  GraphNode,
  | "changed_at"
  | "changed_by"
  | "made_at"
  | "made_by"
  | "parent"
  | "parent_version"
  | "state"
  | "visibility"
> {
  return {
    changed_at: null,
    changed_by: null,
    made_at: null,
    made_by: null,
    parent: null,
    parent_version: null,
    state: "live",
    visibility: "project",
  };
}

/** One page of `edges` referencing `node`, from `offset`, as `GET /api/v1/reference-rows` answers
 *  it: its 20 rows, whether rows follow, and each source it holds rows of with the citing nodes of
 *  all of that source's rows. */
export function referencedByPageAt(
  node: GraphNode,
  edges: readonly GraphEdge[],
  offset = 0
): ReferencedByPage {
  const items = edges.slice(offset, offset + REFERENCED_BY_PAGE_ROWS);
  const nodes = edgesBySource(edges);
  return {
    items,
    limit: REFERENCED_BY_PAGE_ROWS,
    more: offset + REFERENCED_BY_PAGE_ROWS < edges.length,
    node,
    offset,
    sources: [...edgesBySource(items).keys()].map((key) => ({
      key,
      nodes: nodes.get(key)?.nodes.size ?? 0,
    })),
    total: null,
  };
}
