import type { GraphEdge } from "../../api/types";
import { isBlockItemKind } from "./block-reference";
import { blockItem, sourceKey } from "./referenced-by-keys";

/** How a list of what references a node takes its rows from a read's edges: its rows by the
 *  source each is drawn under (`sourceKey`), and the rows the new page's Details leaves out
 *  (`listedEdges` and `groupBySource`, `ReferencedBy.tsx`). A module of its own, with no React, so
 *  a script run by Bun takes a surface's rows from today's whole answer by the same rules. */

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
