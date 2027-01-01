import { useCallback, useMemo, useState } from "react";

import { rowIdOf } from "./assemble";
import type { ConversationNode, NodeOperation } from "./conversation-wire";

export type MoveOperation = Extract<NodeOperation, { readonly op: "move" }>;

interface Placed {
  readonly under: string | null;
  readonly after: string | null | undefined;
}

export interface TreePlacing {
  readonly placing: ReadonlyMap<string, Placed>;
  readonly onPlace: (op: MoveOperation, held: boolean) => void;
}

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

export function placedNodes(
  nodes: readonly ConversationNode[],
  placing: ReadonlyMap<string, Placed>
): readonly ConversationNode[] {
  let placed = nodes;
  for (const [row, place] of placing) placed = placedOne(placed, row, place);
  return placed;
}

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
