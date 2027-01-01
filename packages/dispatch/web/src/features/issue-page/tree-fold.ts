import { isCheck, type TreeNode } from "./issue-tree";

export const DRAWN_LEVELS = 3;

export const NARROW_LEVELS = 1;

export interface OpenedBranches {
  readonly branches: ReadonlySet<string>;
  readonly closed: ReadonlySet<string>;
  readonly deeper: ReadonlySet<string>;
}

export interface TreeRow {
  readonly expanded?: boolean;
  readonly folded?: number;
  readonly level: number;
  readonly node: TreeNode;
  readonly trail: readonly string[];
}

export interface DeeperRow {
  readonly held: number;
  readonly level: number;
  readonly of: TreeNode;
  readonly trail: readonly string[];
}

export type DrawnRow =
  | ({ readonly kind: "node" } & TreeRow)
  | ({ readonly kind: "deeper" } & DeeperRow);

export const NOTHING_OPENED: OpenedBranches = {
  branches: new Set(),
  closed: new Set(),
  deeper: new Set(),
};

function unanswered(node: TreeNode): boolean {
  switch (node.type) {
    case "ask":
      return node.question;
    case "check":
      return isCheck(node) && node.state !== "passed";
    case "decision":
      return node.waiting;
    case "plan_task":
      return false;
    case "requirement":
      return node.counts !== undefined && node.counts.checks === 0;
    case "callout":
    case "child_issue":
    case "comment":
    case "component":
    case "conclusion":
    case "document":
    case "handoff":
    case "image":
    case "issue":
    case "message":
    case "plan_role":
    case "reading":
    case "result":
      return false;
  }
}

export function frontier(root: TreeNode): ReadonlySet<string> {
  const path = new Set<string>();
  const walk = (node: TreeNode, above: readonly string[]): void => {
    if (unanswered(node)) {
      for (const id of above) path.add(id);
    }
    for (const child of node.children) walk(child, [...above, node.id]);
  };
  walk(root, []);
  return path;
}

export function treeRows(
  root: TreeNode,
  opened: OpenedBranches = NOTHING_OPENED,
  above: readonly string[] = [],
  levels: number = DRAWN_LEVELS
): DrawnRow[] {
  const path = frontier(root);
  const rows: DrawnRow[] = [];
  const walk = (node: TreeNode, level: number, trail: readonly string[]): void => {
    const holds = node.children.length > 0;
    const unfolded =
      level === 1 ||
      (holds &&
        !opened.closed.has(node.id) &&
        (opened.branches.has(node.id) || (!node.replaced && path.has(node.id))));
    const toOneLine =
      unfolded && holds && level > levels && !opened.deeper.has(node.id) && !path.has(node.id);
    rows.push({
      ...(holds ? { expanded: unfolded } : {}),
      ...(holds && (!unfolded || toOneLine) ? { folded: node.held } : {}),
      kind: "node",
      level,
      node,
      trail,
    });
    if (!unfolded || !holds) return;
    if (toOneLine) {
      rows.push({ held: node.held, kind: "deeper", level: level + 1, of: node, trail });
      return;
    }
    const below = [...trail, node.id];
    for (const child of node.children) walk(child, level + 1, below);
  };
  walk(root, 1, above);
  return rows;
}

export function pathTo(root: TreeNode, id: string): TreeNode[] | undefined {
  if (root.id === id) return [root];
  for (const child of root.children) {
    const below = pathTo(child, id);
    if (below !== undefined) return [root, ...below];
  }
  return undefined;
}

export function pathAlong(root: TreeNode, ids: readonly string[]): readonly TreeNode[] | undefined {
  if (ids[0] !== root.id) return undefined;
  const path = [root];
  for (const id of ids.slice(1)) {
    const next = path.at(-1)?.children.find((child) => child.id === id);
    if (next === undefined) return undefined;
    path.push(next);
  }
  return path;
}
