import type { Json200, Op } from "./paths";

export type ReferencePage = Json200<Op<"/api/v2/references", "get">>;

export type ReferenceEdge = NonNullable<ReferencePage["items"]>[number];

export type ReferenceNode = Pick<ReferencePage, "node">;

export interface ReferenceLinks extends ReferenceNode {
  edges: ReferenceEdge[] | null;
}

export function referenceNodeOf({ node }: ReferenceNode): ReferenceNode {
  return { node };
}

export function referenceEdgeKey(edge: ReferenceEdge): string {
  const { block, created_at, dependency_kind, kind, node, source_seq } = edge;
  const ends = [node.kind, node.id, node.block_id, block?.id, block?.block_id];
  return JSON.stringify([kind, dependency_kind, created_at, source_seq, ...ends]);
}
