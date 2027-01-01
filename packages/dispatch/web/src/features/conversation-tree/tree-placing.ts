import { useCallback, useMemo, useState } from "react";

import { rowIdOf } from "./assemble";
import type { ConversationNode, NodeOperation } from "./conversation-wire";

/** A move of one node, as the node operations write it. */
export type MoveOperation = Extract<NodeOperation, { readonly op: "move" }>;

/** Where a move put a row: under the row `under` (null, the issue) and after the row `after`
 *  (null, first of its rows; undefined, where the read has it). */
interface Placed {
  readonly under: string | null;
  readonly after: string | null | undefined;
}

/** The rows drawn where a move sent them, and the hand that the moves report to. */
export interface TreePlacing {
  readonly placing: ReadonlyMap<string, Placed>;
  /** A move is sent (`held`), or it ended: the server refused it, or the read after its answer came. */
  readonly onPlace: (op: MoveOperation, held: boolean) => void;
}

/** The row an address names (`dispatch://KEY/comment/ID`, `dispatch://requirement/ID`), or null
 *  for the issue (`dispatch://KEY`). */
export function addressRow(address: string): string | null {
  const parts = address.replace(/^dispatch:\/\//u, "").split("/");
  const [kind, id] = parts.slice(-2);
  return parts.length < 2 || kind === undefined || id === undefined ? null : rowIdOf(kind, id);
}

function rowOf(node: ConversationNode): string {
  return rowIdOf(node.kind, node.id);
}

function parentRow(node: ConversationNode): string | null {
  const { parent } = node;
  return parent === null || parent.kind === "issue" ? null : rowIdOf(parent.kind, parent.id);
}

/** The parent a node under the row `under` reads: the one another node under it reads, else one
 *  made from that row's node. The tree reads only its kind and id. */
function parentUnder(
  nodes: readonly ConversationNode[],
  under: string
): ConversationNode["parent"] | undefined {
  const sibling = nodes.find((node) => parentRow(node) === under);
  if (sibling !== undefined) return sibling.parent;
  const node = nodes.find((each) => rowOf(each) === under);
  return node === undefined
    ? undefined
    : { first_line: "", id: node.id, kind: node.kind, supertag: "" };
}

function placedOne(
  nodes: readonly ConversationNode[],
  row: string,
  { under, after }: Placed
): readonly ConversationNode[] {
  const at = nodes.findIndex((node) => rowOf(node) === row);
  const node = nodes[at];
  if (node === undefined) return nodes;
  const parent =
    parentRow(node) === under ? node.parent : under === null ? null : parentUnder(nodes, under);
  if (parent === undefined) return nodes;
  const moved: ConversationNode = { ...node, parent };
  if (after === undefined) return nodes.map((each) => (each === node ? moved : each));
  const rest = nodes.filter((each) => each !== node);
  const to = after === null ? 0 : rest.findIndex((each) => rowOf(each) === after) + 1;
  if (to === 0 && after !== null) return nodes;
  return [...rest.slice(0, to), moved, ...rest.slice(to)];
}

/** The read's nodes with each row that a move sent drawn at its new place: the tree draws the
 *  rows under one parent in the order of the nodes, so a row placed first goes before all of them
 *  and a row placed after another goes right after that one. */
export function placedNodes(
  nodes: readonly ConversationNode[],
  placing: ReadonlyMap<string, Placed>
): readonly ConversationNode[] {
  let placed = nodes;
  for (const [row, place] of placing) placed = placedOne(placed, row, place);
  return placed;
}

/** The rows that moves sent, drawn at once where they go: each stays placed until the server
 *  refuses its move, or the read that follows the answer has come, and a later move of the same
 *  row takes its place. Each time a row is placed or let go, `hold` keeps its focus through the
 *  commit that draws it in the other place. */
export function useTreePlacing(hold: (row: string) => void): TreePlacing {
  const [placing, setPlacing] = useState<ReadonlyMap<string, Placed>>(() => new Map());
  const onPlace = useCallback(
    (op: MoveOperation, held: boolean) => {
      const row = addressRow(op.node);
      if (row === null) return;
      const under = addressRow(op.under);
      const after =
        op.after === undefined ? undefined : op.after === op.under ? null : addressRow(op.after);
      hold(row);
      setPlacing((before) => {
        if (held) {
          // The newest placement goes last: a row placed after another one that moves in the same
          // write must be placed after that one is.
          const next = new Map(before);
          next.delete(row);
          return next.set(row, { after, under });
        }
        const now = before.get(row);
        if (now === undefined || now.under !== under || now.after !== after) return before;
        const rest = new Map(before);
        rest.delete(row);
        return rest;
      });
    },
    [hold]
  );
  return useMemo(() => ({ onPlace, placing }), [onPlace, placing]);
}
