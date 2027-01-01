import type { TreeNode } from "./issue-tree";
import type { DrawnRow, OpenedBranches } from "./tree-fold";

export function rowPathKey(trail: readonly string[], id?: string): string {
  return (id === undefined ? trail : [...trail, id]).join(">");
}

export function rowKeyOf(row: DrawnRow): string {
  const path = rowPathKey(row.trail, row.kind === "deeper" ? row.of.id : row.node.id);
  return row.kind === "deeper" ? `deeper:${path}` : path;
}

export function nodesInOrder(root: TreeNode): TreeNode[] {
  const found: TreeNode[] = [];
  const walk = (node: TreeNode): void => {
    found.push(node);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return found;
}

export function nextQuestion(root: TreeNode, from: string | undefined): TreeNode | undefined {
  const order = nodesInOrder(root);
  const at = order.findIndex((node) => node.id === from && node.question);
  return order.slice(at + 1).find((node) => node.question);
}

function withoutVersion(reference: string): string {
  return reference.replace(/@v\d+/g, "");
}

export function decisionBehind(root: TreeNode, id: string): TreeNode | undefined {
  const order = nodesInOrder(root);
  const node = order.find((one) => one.id === id);
  if (node === undefined) return undefined;
  const naming = (target: TreeNode): TreeNode | undefined => {
    const addresses = new Set(
      [target.reference, target.id]
        .filter((one): one is string => one !== undefined)
        .map(withoutVersion)
    );
    return order.find(
      (one) =>
        (one.type === "decision" || (one.type === "ask" && one.state === "answered")) &&
        one.chips.some((chip) => addresses.has(withoutVersion(chip.ref)))
    );
  };
  const own = naming(node);
  if (own !== undefined || node.type !== "check") return own;
  for (const requirement of order) {
    if (requirement.type !== "requirement") continue;
    if (!requirement.children.some((child) => child.id === id)) continue;
    const behind = naming(requirement);
    if (behind !== undefined) return behind;
  }
  return undefined;
}

export function everythingOpened(root: TreeNode): OpenedBranches {
  const ids = nodesInOrder(root).map((node) => node.id);
  return { branches: new Set(ids), closed: new Set(), deeper: new Set(ids) };
}
