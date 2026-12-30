import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";

import type { IssueChild } from "../api/types";

type TreeChild = NonNullable<IssueTreeRead["nodes"][number]["child"]>;

/** The tree read of /api/v2 types a status as the closed set of statuses (#17001); the child of
 * /api/v1 that a test builds keeps strings, so the page gives the child and each blocker that type. */
function treeChild(child: IssueChild): TreeChild {
  return {
    ...child,
    blockers: child.blockers.map((blocker) => ({
      ...blocker,
      status: blocker.status as TreeChild["blockers"][number]["status"],
    })),
    status: child.status as TreeChild["status"],
  };
}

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
      child: treeChild(child),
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
