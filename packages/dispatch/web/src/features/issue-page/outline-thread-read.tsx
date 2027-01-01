import type { ReactNode } from "react";

import { compareTimestamps } from "../../lib/timestamps";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import type { TreeNode } from "./issue-tree";
import { conversationItem } from "./outline-writer";

export interface ThreadMark {
  readonly at: string;
  readonly issueKey: string;
  readonly threadId: string;
}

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

export function ThreadReadMark({ mark }: { mark: ThreadMark }): ReactNode {
  const { ref } = useMarkThreadRead({
    enabled: true,
    freshness: EVENT_FRESH,
    newestShownAt: mark.at,
    owner: { issue: mark.issueKey },
    threadId: mark.threadId,
  });
  return (
    <span
      aria-hidden="true"
      className="pointer-events-none absolute inset-x-0 bottom-0 h-px"
      data-thread-read={mark.threadId}
      ref={ref}
    />
  );
}
