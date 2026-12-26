import type { GraphEdge } from "../../api/types";
import { type BlockItemKind, isBlockItemKind } from "./block-reference";

export function blockItem(
  node: GraphEdge["node"]
): (NonNullable<GraphEdge["node"]["parent"]> & { kind: BlockItemKind }) | null {
  const parent = node.parent;
  return node.kind === "block" &&
    node.document === undefined &&
    parent !== null &&
    isBlockItemKind(parent.kind)
    ? { ...parent, kind: parent.kind }
    : null;
}

export function sourceKey(edge: GraphEdge): string {
  return (
    edge.node.document ??
    blockItem(edge.node)?.ref ??
    edge.node.ref ??
    `${edge.node.kind}:${edge.node.id}`
  );
}

export function referencedByRowKey(edge: GraphEdge): string {
  return [
    edge.node.kind,
    edge.node.id,
    edge.kind,
    edge.direction,
    edge.block?.id ?? "",
    edge.created_at,
    edge.source_seq ?? "",
  ].join(":");
}

export function citesFromIssueConversation(edge: GraphEdge, issueKey: string): boolean {
  return (
    isBlockItemKind((blockItem(edge.node) ?? edge.node).kind) && edge.node.issue_key === issueKey
  );
}

export function edgesBySource<E extends GraphEdge>(
  edges: readonly E[]
): Map<string, { edges: E[]; nodes: Set<string> }> {
  const groups = new Map<string, { edges: E[]; nodes: Set<string> }>();
  for (const edge of edges) {
    const key = sourceKey(edge);
    const group = groups.get(key) ?? { edges: [], nodes: new Set<string>() };
    group.edges.push(edge);
    group.nodes.add(`${edge.node.kind}:${edge.node.id}`);
    groups.set(key, group);
  }
  return groups;
}
