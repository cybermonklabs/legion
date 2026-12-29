import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Ask } from "../../api/types";
import { documentItemPath } from "../refs/routes";
import { ASK_APPROVAL_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";

/** The path that opens the approval's document at this ask. */
export function askApprovalPath(ask: Ask): string | undefined {
  const { approval, approval_artifact: artifact } = ask;
  if (approval === undefined || artifact === undefined) return undefined;
  return documentItemPath(
    {
      issue_key: ask.issue_key,
      kind: "doc",
      primary: artifact.primary,
      project: artifact.project,
      session_id: null,
      slug: artifact.slug,
    },
    { id: ask.id, kind: "ask" }
  );
}

export function AskApprovalLink({ ask, marks }: { ask: Ask; marks?: TextMarks }): ReactNode {
  const { approval } = ask;
  const route = askApprovalPath(ask);
  if (approval === undefined || route === undefined) {
    return null;
  }
  return (
    <Link className="underline" to={route} {...marks?.pageChrome}>
      {authored(marks, approval.name)}
      {`, ${ASK_APPROVAL_WORDS.version} `}
      {authored(marks, approval.version)}
    </Link>
  );
}
