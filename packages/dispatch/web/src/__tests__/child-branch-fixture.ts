import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";

import type { IssueChild } from "../api/types";

export function childBranchPage(
  issueKey: string,
  children: readonly IssueChild[],
  cursor: string | null = null
): IssueTreeRead {
  return {
    issue: issueKey,
    comments_before: null,
    converted: false,
    cursor,
    documents: null,
    document_nodes: [],
    nodes: children.map((child) => ({
      attributes: {},
      author: [],
      child,
      child_count: child.subtree_total - 1,
      id: child.key,
      kind: "issue",
      made_at: null,
      parent: { first_line: "", id: issueKey, kind: "issue", supertag: "issue" },
      rank: null,
      role: "tree",
      state: "live",
      supertag: "issue",
      text: child.title,
      visibility: "project",
    })),
    remaining: cursor === null ? null : 1,
    tuples: [],
  };
}
