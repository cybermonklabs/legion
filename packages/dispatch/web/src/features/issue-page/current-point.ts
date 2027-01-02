import { useMemo } from "react";

import { compareTimestamps } from "../../lib/timestamps";
import type { TreeNode } from "./issue-tree";
import { conversationItem, type OutlineWriter, useOutlineWriter } from "./outline-writer";
import type { NodeType } from "./page-words";
import type { DrawnRow } from "./tree-fold";
import { rowKeyOf } from "./tree-keys";

export type PointMark = "here" | "path";

export type PointAim = Pick<OutlineWriter, "reply" | "statement">;

interface Placement {
  readonly node: TreeNode;
  readonly path: readonly string[];
}

function editedPlacements(root: TreeNode): Placement[] {
  const found: Placement[] = [];
  const walk = (node: TreeNode, above: readonly string[]): void => {
    if (node.transcluded) return;
    const path = [...above, node.id];
    found.push({ node, path });
    for (const child of node.children) walk(child, path);
  };
  walk(root, []);
  return found;
}

function aimedAt(aim: PointAim): ((node: TreeNode) => boolean) | undefined {
  const { reply, statement } = aim;
  if (statement !== undefined) return (node) => node.id === statement.row;
  if (reply !== null) {
    const kind = reply.parentKind === "message" ? "comment" : reply.parentKind;
    return (node) => {
      const item = conversationItem(node);
      return item !== undefined && item.id === reply.id && item.kind === kind;
    };
  }
  return undefined;
}

const ACTS: Readonly<Partial<Record<NodeType, true>>> = {
  ask: true,
  comment: true,
  message: true,
};

function newestAct(placements: readonly Placement[]): Placement | undefined {
  let newest: { readonly at: string; readonly placement: Placement } | undefined;
  const consider = (placement: Placement, at: string | undefined): void => {
    if (at !== undefined && (newest === undefined || compareTimestamps(at, newest.at) >= 0)) {
      newest = { at, placement };
    }
  };
  for (const placement of placements) {
    if (ACTS[placement.node.type] !== true) continue;
    consider(placement, placement.node.at);
    consider(placement, placement.node.answer?.at);
  }
  return newest?.placement;
}

export function currentPath(root: TreeNode, aim: PointAim): readonly string[] | undefined {
  const placements = editedPlacements(root);
  const aimed = aimedAt(aim);
  if (aimed !== undefined) return placements.find(({ node }) => aimed(node))?.path;
  const question = placements.find(({ node }) => node.type === "ask" && node.waiting);
  return (question ?? newestAct(placements))?.path;
}

function depthOnPath(row: DrawnRow, path: readonly string[]): number | undefined {
  if (row.kind !== "node") return undefined;
  const depth = row.trail.length;
  if (row.node.id !== path[depth]) return undefined;
  return row.trail.every((id, index) => id === path[index]) ? depth : undefined;
}

export function pointMarks(
  rows: readonly DrawnRow[],
  path: readonly string[] | undefined
): ReadonlyMap<string, PointMark> {
  const marks = new Map<string, PointMark>();
  if (path === undefined) return marks;
  const point = rows.find((row) => depthOnPath(row, path) === path.length - 1);
  if (point !== undefined) return marks.set(rowKeyOf(point), "here");
  for (const row of rows) {
    if (depthOnPath(row, path) !== undefined) marks.set(rowKeyOf(row), "path");
  }
  return marks;
}

export function useCurrentPoint(root: TreeNode): readonly string[] | undefined {
  const writer = useOutlineWriter();
  const reply = writer?.reply ?? null;
  const statement = writer?.statement;
  return useMemo(() => currentPath(root, { reply, statement }), [root, reply, statement]);
}
