import type { IssueNode, Tree } from "../shared/types";

export type IssueRecord = Omit<IssueNode, "children">;

export function createTree(root: string, records: IssueRecord[], related: string[]): Tree | null {
  const nodes = new Map<string, IssueNode>();
  for (const record of records) nodes.set(record.key, { ...record, children: [] });
  if (!nodes.has(root)) return null;
  for (const node of nodes.values()) {
    if (node.parentKey !== null) nodes.get(node.parentKey)?.children.push(node.key);
  }
  const relatedRoots = related.filter((key) => key !== root && nodes.has(key));
  const seen = new Set<string>();
  const ordered: IssueNode[] = [];
  function visit(key: string) {
    const node = nodes.get(key);
    if (!node || seen.has(key)) return;
    seen.add(key);
    node.children.sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
    ordered.push(node);
    for (const child of node.children) visit(child);
  }
  visit(root);
  for (const key of relatedRoots) visit(key);
  return { root, relatedRoots, nodes: ordered };
}
