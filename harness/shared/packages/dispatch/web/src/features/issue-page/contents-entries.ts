import { isViewer } from "../refs/actor";
import type { TreeNode } from "./issue-tree";

export function isContentsEntry(
  parent: TreeNode,
  child: TreeNode,
  viewer: string | undefined,
  producing: ReadonlySet<string>
): boolean {
  if (child.transcluded) return false;
  if (child.type === "ask") return true;
  if (child.type !== "comment" && child.type !== "message") return false;
  if (parent.type === "comment" || parent.type === "message") return false;
  if (child.author === undefined || !isViewer(child.author, viewer)) return false;
  return child.type === "comment" || producing.has(child.id);
}

export function producingMessages(root: TreeNode): ReadonlySet<string> {
  const ids = new Set<string>();
  const walk = (node: TreeNode): void => {
    const inThread = node.type === "comment" || node.type === "message";
    for (const child of node.children) {
      if (child.transcluded) continue;
      if (!inThread && child.type === "message" && placesNode(child)) ids.add(child.id);
      walk(child);
    }
  };
  walk(root);
  return ids;
}

function placesNode(message: TreeNode): boolean {
  return message.children.some(
    (child) => !child.transcluded && (child.type !== "message" || placesNode(child))
  );
}
