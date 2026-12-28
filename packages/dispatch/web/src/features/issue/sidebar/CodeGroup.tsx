import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router-dom";

import type { Artifact, ExternalLink, IssueDetails } from "../../../api/types";
import { CappedGroup } from "../../../components/CappedGroup";
import { dsGhostControlStart } from "../../../components/design-controls";
import { linkHoverText, linkText, textMutedOnSurface } from "../../../theme/shell-classes";
import { PROPERTY_LABELS as SHARED_PROPERTY_LABELS } from "../../issue-page/property-labels";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { GitHubLink, isPullRequestLink } from "../GitHubLink";
import { IssueComponentsLine } from "../IssueComponentsLine";
import { CODE_GROUP_ID, EmptyValue, SidebarGroup, SidebarRow } from "../IssueSidebar";
import { RepoControl, type RepoControlFailure } from "../RepoControl";

/** The issue's documents and files: the count, as the control that opens them, and the list it
 *  opens (the design's 11.2, Code; step 9's review, fix 29). The control's words are the count,
 *  the bare number in the quiet colour after the row's label, with no brackets (the design's
 *  22.4 fault 19; the triage's item 57: "(697)"), and its name is the row's label with that
 *  count after it, so a voice reader says what it reads and a screen reader hears which count
 *  it is (WCAG 2.5.3). Every document is one press from it, with no cap and no "+N": the list
 *  the press opens draws them all. */
function FilesAndDocuments({
  documents,
  issueKey,
}: {
  documents: readonly Artifact[];
  issueKey: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  return (
    <span className="flex min-w-0 flex-col items-start gap-1">
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label={`${SHARED_PROPERTY_LABELS.files} ${documents.length}`}
        // At least 32 px wide, about as wide as "(1)" was: a count of one digit drew a box of
        // 24 px, which starts 8 px left of the value's edge (`dsGhostControlStart`), and its
        // 44 px press square then reached past the window's edge at 390 px, where a press lands
        // on nothing (the press-square audit of `e2e/header-ask-card.e2e.ts`).
        className={`${dsGhostControlStart} min-w-8 ${textMutedOnSurface}`}
        data-sidebar-files-count=""
        onClick={() => setOpen((shown) => !shown)}
        type="button"
      >
        {documents.length}
      </button>
      {open ? (
        <span className="flex min-w-0 flex-col items-start gap-1" id={panelId}>
          {documents.map((document) => (
            <Link
              className={`min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
              key={document.id}
              to={buildIssuePath({ key: issueKey, kind: "artifact", slug: document.slug })}
            >
              {document.name}
            </Link>
          ))}
        </span>
      ) : null}
    </span>
  );
}

/** One row of links, each a pull request or another link the issue carries: 10 then "+N", 3 on
 *  a phone, or "None". */
function LinkList({
  deferDetails,
  label,
  links,
  max,
  name,
}: {
  deferDetails: boolean;
  label: string;
  links: readonly ExternalLink[];
  max: number;
  name: string;
}): ReactNode {
  if (links.length === 0) return <EmptyValue>None</EmptyValue>;
  return (
    <CappedGroup
      className="flex min-w-0 flex-col items-start gap-1"
      label={label}
      max={max}
      name={name}
    >
      {links.map((link) => (
        // Each link is words of its own line, not a control (the design's Part 5, 21.2 rule 3):
        // an inline link in a box that wraps it as words.
        <span className="min-w-0 max-w-full text-sm" key={link.url}>
          <GitHubLink deferDetails={deferDetails} inline link={link} />
        </span>
      ))}
    </CappedGroup>
  );
}

/**
 * The sidebar's Code group (the design's Part 2, 11.2): every linked pull request, the other
 * links, the repository the issue's work lands in, its components, and its documents and files
 * as one count one press from the list.
 */
export function CodeGroup({
  deferLinkDetails,
  isClosed,
  issue,
  listMax,
  saving,
  sayRepoFailure,
}: {
  deferLinkDetails: boolean;
  isClosed: boolean;
  issue: IssueDetails;
  /** How many links each list shows before its "+N": 10, and 3 on a phone. */
  listMax: number;
  saving: boolean;
  /** Says a refused repository in the row's own line, where the page says it here. */
  sayRepoFailure: ((failure: RepoControlFailure) => ReactNode) | undefined;
}): ReactNode {
  const pullRequests: ExternalLink[] = [];
  const otherLinks: ExternalLink[] = [];
  for (const link of issue.external_links ?? []) {
    (isPullRequestLink(link) ? pullRequests : otherLinks).push(link);
  }
  const documents = issue.artifacts ?? [];
  return (
    <SidebarGroup id={CODE_GROUP_ID} title="Code">
      <SidebarRow label="Pull requests">
        <LinkList
          deferDetails={deferLinkDetails}
          label="pull requests"
          links={pullRequests}
          max={listMax}
          name="pull-requests"
        />
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.external_links}>
        <LinkList
          deferDetails={deferLinkDetails}
          label="links"
          links={otherLinks}
          max={listMax}
          name="links"
        />
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.repository}>
        {/* The row draws the label, so each of these draws its value alone (`inRow`): the
            repository as a control that says what it holds, and the components as chips. */}
        <RepoControl
          disabled={isClosed || saving}
          inRow
          issueKey={issue.key}
          parentKey={issue.parent ?? undefined}
          project={issue.project}
          projectsFreshness={EVENT_FRESH}
          repo={issue.repo}
          resolvedRepo={issue.resolved_repo}
          sayFailure={sayRepoFailure}
        />
      </SidebarRow>
      <SidebarRow label={SHARED_PROPERTY_LABELS.components}>
        <IssueComponentsLine inRow issue={issue} />
      </SidebarRow>
      {/* The count, as the control that opens the issue's documents and files (the design's
          11.2, Code; step 9's review, fix 29): the row drew a capped list with a "+676" after
          it, which filled the sidebar with names nobody asked for. Every document stays one
          press from the count. */}
      <SidebarRow label={SHARED_PROPERTY_LABELS.files}>
        {documents.length === 0 ? (
          <EmptyValue>None</EmptyValue>
        ) : (
          <FilesAndDocuments documents={documents} issueKey={issue.key} />
        )}
      </SidebarRow>
    </SidebarGroup>
  );
}
