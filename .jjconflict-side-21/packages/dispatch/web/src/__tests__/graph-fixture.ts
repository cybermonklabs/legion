import type { GraphReferences } from "../api/types";

export type GraphNode = GraphReferences["node"];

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
