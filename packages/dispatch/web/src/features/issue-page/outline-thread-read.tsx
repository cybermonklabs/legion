import { compareTimestamps } from "../../lib/timestamps";
import type { ThreadMark } from "../threads/ThreadReadMark";
import type { TreeNode } from "./issue-tree";
import { conversationItem } from "./outline-writer";

export function threadMarks(root: TreeNode): ReadonlyMap<string, ThreadMark> {
  const marks = new Map<string, ThreadMark>();
  const visit = (node: TreeNode): void => {
    const item = conversationItem(node);
    if (item === undefined) {
      for (const child of node.children) visit(child);
      return;
    }
    let newest: { readonly at: string; readonly node: string } | undefined;
    const consider = (id: string, at: string | undefined) => {
      if (at !== undefined && (newest === undefined || compareTimestamps(at, newest.at) > 0)) {
        newest = { at, node: id };
      }
    };
    const replies = (entry: TreeNode): void => {
      for (const child of entry.children) {
        if (conversationItem(child) === undefined) {
          visit(child);
          continue;
        }
        consider(child.id, child.at);
        consider(child.id, child.answer?.at);
        replies(child);
      }
    };
    consider(node.id, node.answer?.at);
    replies(node);
    if (newest !== undefined) {
      marks.set(newest.node, { at: newest.at, issueKey: root.id, threadId: item.id });
    }
  };
  visit(root);
  return marks;
}
