import type { GraphEdge } from "../../api/types";
import { type BlockItemKind, isBlockItemKind } from "./block-reference";

/** The keys a list of what references a node tells its rows and sources apart by. A module that
 *  imports only types and `./block-reference`, so a check can copy it alone into a tree that holds
 *  none of this list's other modules. */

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
