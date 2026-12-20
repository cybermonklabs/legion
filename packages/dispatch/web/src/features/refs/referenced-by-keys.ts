import type { GraphEdge } from "../../api/types";
import { type BlockItemKind, isBlockItemKind } from "./block-reference";

/** The keys a list of what references a node tells its rows and sources apart by, and how it takes
 *  its rows from a read's edges: its rows by source (`edgesBySource`) and the rows the new page's
 *  Details leaves out (`citesFromIssueConversation`). A module that imports only types and
 *  `./block-reference`, so a script run by Bun takes a surface's rows from today's whole answer by
 *  the same rules, and a check can copy it alone into a tree that holds none of this list's other
 *  modules. */

/** The ask, comment or message a graph node is a block of: its parent, for a block node naming
 *  no document (`ask/<uuid>#b2`, `comment/<uuid>#b2`, `message/<uuid>#b1`); null for any
 *  other node, as the read itself carries null for a node with no parent. A part of an ask reads
 *  as its ask, as a block of a comment reads as its comment: one set of item kinds says which
 *  (`isBlockItemKind`). */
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

/** The source a list draws `edge` under: the citing node's document, else the ask, comment or
 *  message a block of one belongs to (`blockItem`), else the node itself, by its reference or
 *  else by its kind and id. A document that both holds an ask's anchor and mentions it is one
 *  source, and so is a document attached to an issue with each of its blocks that cites it. */
export function sourceKey(edge: GraphEdge): string {
  return (
    edge.node.document ??
    blockItem(edge.node)?.ref ??
    edge.node.ref ??
    `${edge.node.kind}:${edge.node.id}`
  );
}

/** What tells one row of a list from every other: its citing node, its kind, its direction and
 *  the block of the read's node it meets. */
export function referencedByRowKey(edge: GraphEdge): string {
  return `${edge.node.kind}:${edge.node.id}:${edge.kind}:${edge.direction}:${edge.block?.id ?? ""}`;
}

/** Whether `edge`'s citing item - the node, or the ask, comment or message a block of one belongs
 *  to (`blockItem`) - is an ask, comment or message of the issue `issueKey`: a row the new page's
 *  Details leaves out, since that page's outline is the issue's conversation. */
export function citesFromIssueConversation(edge: GraphEdge, issueKey: string): boolean {
  return (
    isBlockItemKind((blockItem(edge.node) ?? edge.node).kind) && edge.node.issue_key === issueKey
  );
}

/** `edges` by source (`sourceKey`), each source in the place of its first edge and its edges in
 *  their order, with the distinct citing nodes among them (`<kind>:<id>`): more than one only when
 *  blocks of one document, or of one ask, comment or message, cite the node. */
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
