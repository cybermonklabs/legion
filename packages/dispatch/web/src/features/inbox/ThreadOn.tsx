import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { OpenAskOwner } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";

/**
 * What an Inbox thread is on, as the head of each of its messages names it between the author and
 * the time: "on" and the issue's key, a link to the issue whose accessible name is the key and
 * then the issue's title and whose hover title is the issue's title, or "on" and the project
 * document's name, a link to the document. A session's title can start with another issue's key,
 * so the key the thread is on is named here, beside it. The key is never cut. A thread on neither
 * - an Agent row's, and every thread drawn off the Inbox - names nothing.
 */
export function ThreadOn({ owner }: { owner: OpenAskOwner | null | undefined }): ReactNode {
  const issue = owner?.issue;
  if (issue !== undefined) {
    return (
      <>
        {" on "}
        <Link
          aria-label={`${issue.key} ${issue.title}`}
          className={`whitespace-nowrap underline ${linkText} ${linkHoverText}`}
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
        className={`underline ${linkText} ${linkHoverText}`}
        to={buildProjectPath({ kind: "document", project: document.project, slug: document.slug })}
      >
        {document.name}
      </Link>
    </>
  );
}
