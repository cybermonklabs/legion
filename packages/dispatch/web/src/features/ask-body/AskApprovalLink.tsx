import type { Ask, AskApprovalDocument } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { artifactQueryOptions } from "../../api/queries";
import { useNearScreen } from "../../hooks/useQueriesOnScreen";
import { pageMutedText } from "../../theme/shell-classes";
import { approvalDocuments } from "../doc/approval-documents";
import { documentItemPath } from "../refs/routes";
import { ASK_APPROVAL_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";

interface DocumentPlace {
  readonly primary: boolean;
  readonly project: string;
  readonly slug: string;
}

export type DocumentLinkLook = "line" | "record";

const LINK_CLASS: Readonly<Record<DocumentLinkLook, string>> = {
  line: "underline",
  record: "inline-block max-w-full font-medium text-prose-link underline wrap-anywhere",
};

function DocumentLink({
  ask,
  document,
  failed = false,
  look,
  marks,
  place,
}: {
  ask: Ask;
  document: Pick<AskApprovalDocument, "name" | "version">;
  failed?: boolean;
  look: DocumentLinkLook;
  marks: TextMarks | undefined;
  place: DocumentPlace | undefined;
}): ReactNode {
  const words = (
    <>
      {authored(marks, document.name)}
      {look === "record" ? "\u00a0v" : `, ${ASK_APPROVAL_WORDS.version} `}
      {authored(marks, document.version)}
    </>
  );
  if (place === undefined) {
    return (
      <span className={failed ? pageMutedText : undefined} {...marks?.pageChrome}>
        {words}
      </span>
    );
  }
  const route = documentItemPath(
    {
      issue_key: ask.issue_key,
      kind: "doc",
      primary: place.primary,
      project: place.project,
      session_id: null,
      slug: place.slug,
    },
    { id: ask.id, kind: "ask" },
    document.version
  );
  return (
    <Link className={LINK_CLASS[look]} to={route} {...marks?.pageChrome}>
      {words}
    </Link>
  );
}

function CoveredDocumentLink({
  ask,
  document,
  look,
  marks,
}: {
  ask: Ask;
  document: AskApprovalDocument;
  look: DocumentLinkLook;
  marks: TextMarks | undefined;
}): ReactNode {
  const [near, nearRef] = useNearScreen();
  const read = useQuery({ ...artifactQueryOptions(document.artifact_id), enabled: near });
  return (
    <span ref={nearRef}>
      <DocumentLink
        ask={ask}
        document={document}
        failed={read.isLoadingError}
        look={look}
        marks={marks}
        place={read.data}
      />
    </span>
  );
}

export function AskApprovalLink({
  ask,
  look = "line",
  marks,
}: {
  ask: Ask;
  look?: DocumentLinkLook;
  marks?: TextMarks;
}): ReactNode {
  const { approval, approval_artifact: artifact } = ask;
  if (approval === undefined || artifact === undefined) {
    return null;
  }
  const others = approvalDocuments(approval).filter(
    (document) => document.artifact_id !== approval.artifact_id
  );
  return (
    <>
      <DocumentLink ask={ask} document={approval} look={look} marks={marks} place={artifact} />
      {others.map((document, index) => (
        <Fragment key={document.artifact_id}>
          <span className="whitespace-pre" {...marks?.pageChrome}>
            {index === others.length - 1 ? ` ${ASK_APPROVAL_WORDS.and} ` : ", "}
          </span>
          <CoveredDocumentLink ask={ask} document={document} look={look} marks={marks} />
        </Fragment>
      ))}
    </>
  );
}
