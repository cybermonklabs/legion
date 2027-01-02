import type { GraphEdge } from "@legion/contracts";
import type { ReferenceEdge, ReferenceNode, ReferencePage } from "../api/reference-links";
import { edgesBySource } from "../features/refs/referenced-by-keys";
import {
  REFERENCED_BY_PAGE_ROWS,
  type ReferencedByPage,
} from "../features/refs/referenced-by-pages";

export type GraphNode = ReferenceNode["node"];

export function graphNode(fields: Partial<GraphNode> & Pick<GraphNode, "id" | "kind">): GraphNode {
  return { ...graphNodeFields(), ...fields };
}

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
      rows: nodes.get(key)?.edges.length ?? 0,
    })),
    total: null,
  };
}

export function referencePage(node: GraphNode, items: ReferenceEdge[] = []): ReferencePage {
  return { items, limit: 200, node, offset: 0, total: items.length };
}
