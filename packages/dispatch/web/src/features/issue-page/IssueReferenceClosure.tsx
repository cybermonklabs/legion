import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { pageRowAct } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { buildReferencePath, documentRoute, isAgentArtifact } from "../refs/routes";
import { useListPages } from "./details-leaves";
import { authorText, pageChrome } from "./page-structure";
import { REFERENCE_CLOSURE_WORDS } from "./page-words";

function artifactPath(artifact: Artifact): string {
  // A conversation's picture has its own page, under its agent's session.
  if (isAgentArtifact(artifact)) {
    return buildReferencePath(documentRoute(artifact));
  }
  return artifact.issue_key === null
    ? buildProjectPath({
        kind: "document",
        project: artifact.project,
        slug: artifact.slug,
      })
    : buildIssuePath({
        key: artifact.issue_key,
        kind: "artifact",
        slug: artifact.slug,
      });
}

/** Who owns an artifact, as a References entry names it: its issue or its project by its key, or
 *  the agent whose conversation holds it by the page's word for an agent and the agent's name.
 *  The key and the name are their authors', as the list of what references a row draws another
 *  issue's key (`NodeReferences.tsx`'s `ReferenceList`). */
function ArtifactOwner({ artifact }: { artifact: Artifact }): ReactNode {
  if (artifact.issue_key !== null) return <span {...authorText}>{artifact.issue_key}</span>;
  if (!isAgentArtifact(artifact)) return <span {...authorText}>{artifact.project}</span>;
  return (
    <>
      {REFERENCE_CLOSURE_WORDS.agent}{" "}
      <span {...authorText}>
        <AgentName inline sessionId={artifact.session_id} storedTitle={undefined} />
      </span>
    </>
  );
}

/** How far an entry is from the issue's own documents, in the page's words: "referenced
 *  directly" where one of them references it, and else the number of references followed to
 *  reach it, which is the read's own number, then "references away". */
function Distance({ depth }: { depth: number }): ReactNode {
  if (depth === 1) return REFERENCE_CLOSURE_WORDS.directly;
  return (
    <>
      <span {...authorText}>{depth}</span> {REFERENCE_CLOSURE_WORDS.away}
    </>
  );
}

/**
 * The issue's reference closure: every artifact reachable by following references from the
 * issue's own, up to 8 hops - a different thing from one artifact's own "Referenced by" list.
 * It was drawn at the head of the issue's Artifacts list; the spec gives it no home of its own
 * (the Design's "Where each thing goes" moves an artifact's references to the artifact's own
 * page), so it stays with the issue's artifacts on each one's own page, read only once one is
 * opened: what the opened document references (part N's R2). It is drawn open, as every list
 * beside an opened document is, 20 members at a time, with the control under them that says how
 * many are left and draws the next 20 (part M's `useListPages`, root R40).
 *
 * Its words are the page's own (part N's R9, `REFERENCE_CLOSURE_WORDS`): its heading, the word
 * before an agent, how far each entry is, and the line under a read that stopped short. The count
 * of its entries, each entry's name, its owner's key or name and the number of references away
 * are their authors', and marked so. No entry names the kind of node it was reached through:
 * that is the model's token, and no word of the page's.
 */
export function IssueReferenceClosure({ issueKey }: { issueKey: string }): ReactNode {
  const references = useQuery({
    queryKey: ["issue", issueKey, "references"],
    queryFn: () => api.getIssueReferences(issueKey),
  });
  const pages = useListPages<HTMLUListElement>();
  const members = references.data?.members ?? [];
  if (members.length === 0) {
    return null;
  }

  return (
    // Drawn in the page's colours (part N's R13), as the versions and what references the
    // document are beside it (`DocumentVersions.tsx`, `document-references.tsx`).
    <section
      aria-label={REFERENCE_CLOSURE_WORDS.region}
      className={`space-y-2 rounded-lg border p-3 ${pageLineBorder}`}
    >
      <h3 className={`text-sm font-semibold ${pageMutedText}`} {...pageChrome}>
        {REFERENCE_CLOSURE_WORDS.region} (<span {...authorText}>{members.length}</span>)
      </h3>
      <ul className="space-y-2" ref={pages.list}>
        {members.slice(0, pages.drawn).map(({ artifact, depth }) => (
          <li className={`rounded-lg border p-3 text-sm ${pageLineBorder}`} key={artifact.id}>
            <Link
              className={`font-medium underline ${pageInkText} ${pageRowAct}`}
              to={artifactPath(artifact)}
              {...authorText}
            >
              {artifact.name}
            </Link>
            <p className={pageQuietText} {...pageChrome}>
              <ArtifactOwner artifact={artifact} /> · <Distance depth={depth} />
            </p>
          </li>
        ))}
      </ul>
      {pages.more(members.length)}
      {references.data?.truncated === true ? (
        <p className={`text-sm ${pageQuietText}`} {...pageChrome}>
          {REFERENCE_CLOSURE_WORDS.truncated}
        </p>
      ) : null}
    </section>
  );
}
