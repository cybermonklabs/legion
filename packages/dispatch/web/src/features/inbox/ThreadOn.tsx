import type { OpenAskOwner } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { useWithinIssue } from "./within-issue";

export function ThreadOn({ owner }: { owner: OpenAskOwner | null | undefined }): ReactNode {
  const issue = owner?.issue;
  const within = useWithinIssue(issue?.key);
  if (within) return null;
  if (issue !== undefined) {
    return (
      <>
        {" on "}
        <Link
          aria-label={`${issue.key} ${issue.title}`}
          className={`whitespace-nowrap ${linkText} ${linkHoverText}`}
          title={issue.title}
          to={buildIssuePath({ key: issue.key, kind: "issue" })}
        >
          {issue.key}
        </Link>
      </>
    );
  }
  const document = owner?.document;
  if (document === undefined) return null;
  return (
    <>
      {" on "}
      <Link
        className={`${linkText} ${linkHoverText}`}
        to={buildProjectPath({ kind: "document", project: document.project, slug: document.slug })}
      >
        {document.name}
      </Link>
    </>
  );
}
