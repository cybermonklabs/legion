import type { ReactNode } from "react";
import { buildIssuePath } from "../../refs/page-routes";
import type { TreeRow } from "../assemble";
import { descendantOf } from "./descendant-checks";

export function DescendantIssue({ row }: { readonly row: TreeRow }): ReactNode {
  const issue = descendantOf(row.node)?.issue;
  if (issue === undefined) return null;
  return (
    <a
      className="dispatch-inline-link mb-1 block w-fit text-xs text-page-muted underline"
      data-tree-issue={issue}
      href={buildIssuePath({ key: issue, kind: "issue" })}
    >
      {issue}
    </a>
  );
}
