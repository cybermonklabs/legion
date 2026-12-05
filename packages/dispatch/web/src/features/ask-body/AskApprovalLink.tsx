import { useQuery } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import type { Ask, AskApprovalDocument } from "../../api/types";
import { approvalDocuments } from "../doc/form-refusals";
import { documentItemPath } from "../refs/routes";
import { ASK_APPROVAL_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";

/**
 * The documents an approval ask asks about, each as a link naming the document and the version
 * it asked (`approval.version`, kept current while the request is open — see `AskApproval`): the
 * document the request names first, then every other document the one request covers, "and"
 * before the last - "spec.md, version 19 and verification.md, version 3". A request that covers
 * two documents linked the first alone, on the open card and on its record, so a reader of
 * either never reached the second from it (CR-21; the triage's item 70). Built through
 * `documentItemPath`, the same shape every in-app thread link uses: it opens the document's
 * current route, never a historical `@vN` snapshot, with this ask selected in the margin. A
 * reader who follows it after the document has moved further still reaches the live document,
 * with the approve controls in view, and the text beside it keeps saying which version the
 * request named. A host that hands `marks` gets each link inside the mark of the body's own
 * words, and each document's name and its number inside it in the mark of a value
 * (`AskBodyProps.marks`).
 */
export function AskApprovalLink({ ask, marks }: { ask: Ask; marks?: TextMarks }): ReactNode {
  const { approval, approval_artifact: artifact } = ask;
  if (approval === undefined || artifact === undefined) {
    return null;
  }
  const others = approvalDocuments(approval).filter(
    (document) => document.artifact_id !== approval.artifact_id
  );
  return (
    <>
      <DocumentLink
        ask={ask}
        marks={marks}
        name={approval.name}
        place={artifact}
        version={approval.version}
      />
      {others.map((document, index) => (
        <Fragment key={document.artifact_id}>
          {/* `whitespace-pre`, as the words inside each link hold it below. */}
          <span className="whitespace-pre" {...marks?.pageChrome}>
            {index === others.length - 1 ? ` ${ASK_APPROVAL_WORDS.and} ` : ", "}
          </span>
          <CoveredDocumentLink ask={ask} document={document} marks={marks} />
        </Fragment>
      ))}
    </>
  );
}

/** A document the request covers besides the one it names first: the ask carries its name and
 *  version, and its address comes from its own read, which the document's page and the
 *  approval's reading pane share (`["artifact", id]`). Until that read lands it draws the same
 *  words with no link, so the line keeps its words while the link arrives. */
function CoveredDocumentLink({
  ask,
  document,
  marks,
}: {
  ask: Ask;
  document: AskApprovalDocument;
  marks: TextMarks | undefined;
}): ReactNode {
  const place = useQuery({
    queryFn: () => api.getArtifact(document.artifact_id),
    queryKey: ["artifact", document.artifact_id],
  }).data;
  return (
    <DocumentLink
      ask={ask}
      marks={marks}
      name={document.name}
      place={place}
      version={document.version}
    />
  );
}

/** One document's link: its name, ", version", and its number. With no `place` yet, the same
 *  words with no link. */
function DocumentLink({
  ask,
  marks,
  name,
  place,
  version,
}: {
  ask: Ask;
  marks: TextMarks | undefined;
  name: string;
  place: { readonly primary: boolean; readonly project: string; readonly slug: string } | undefined;
  version: number;
}): ReactNode {
  const words = (
    <>
      {authored(marks, name)}
      {/* `whitespace-pre`: below 80rem under a finger every link is an inline flex box
          (`styles.css`), so each child of it is a flex item and the edge spaces of this text
          collapse - "spec.md, version22" (the triage's item 24). */}
      <span className="whitespace-pre">{`, ${ASK_APPROVAL_WORDS.version} `}</span>
      {authored(marks, version)}
    </>
  );
  if (place === undefined) {
    return <span {...marks?.pageChrome}>{words}</span>;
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
    { id: ask.id, kind: "ask" }
  );
  return (
    <Link className="underline" data-ask-approval-link="" to={route} {...marks?.pageChrome}>
      {words}
    </Link>
  );
}
