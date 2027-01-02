import type { IssueDetails } from "@legion/contracts";
import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { Sign } from "@legion/design/forms";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { CappedGroup } from "../../../components/CappedGroup";
import { ListMoreControl } from "../../../components/ShowMore";
import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { pageRowHoverBg } from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { artifactSign } from "../../artifacts/artifact-signs";
import { GitHubLink, isPullRequestLink } from "../../issue/GitHubLink";
import {
  COMPONENT_CHIP,
  componentChipIds,
  IssueComponentsLine,
} from "../../issue/IssueComponentsLine";
import { RepoControl, type RepoControlFailure } from "../../issue/RepoControl";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { DetailsErrorLine } from "../details-error";
import { useListPages } from "../details-leaves";
import { authorText, pageChrome } from "../page-structure";
import { FILE_WORDS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { firstUsable } from "../usable-control";
import {
  closedStoppedNote,
  GROUP_TITLES,
  groupHeading,
  groupId,
  NoneValue,
  rowMarks,
  useGroupMax,
} from "./group-parts";
import { OpensDetailsAt, OpensDetailsOnRefusal } from "./refusal-opens";

export function CodeGroup({
  fold,
  isClosed,
  issue,
  reading,
}: {
  fold: PropertyGroupFold;
  isClosed: boolean;
  issue: IssueDetails;
  reading: boolean;
}): ReactNode {
  const max = useGroupMax();
  const links = issue.external_links ?? [];
  const pullRequests = links.filter((link) => link.kind === "github_pr" || isPullRequestLink(link));
  const otherLinks = links.filter((link) => !pullRequests.includes(link));
  const componentPages = useListPages<HTMLDivElement>();
  const componentChips = componentChipIds(issue.components).length;
  const repoValue = useRef<HTMLDivElement>(null);
  const repoRetry = useRetryHandOff(() =>
    firstUsable(
      repoValue.current?.querySelector<HTMLElement>("input"),
      ...(repoValue.current?.querySelectorAll<HTMLElement>("button") ?? []),
      groupHeading("code")
    )
  );
  const sayRepoFailure = (failure: RepoControlFailure): ReactNode => (
    <>
      <OpensDetailsAt row="repository" />
      <DetailsErrorLine
        message={
          closedStoppedNote(
            { error: failure.stopped, isClosed },
            `the repository of ${issue.key}`,
            "repository"
          ) ?? failure.message
        }
        onRetry={isClosed ? undefined : failure.retry}
        {...repoRetry}
      />
    </>
  );
  return (
    <PropertyGroup fold={fold} id={groupId("code")} title={GROUP_TITLES.code}>
      <Property label={PROPERTY_LABELS.pull_request} marks={rowMarks(PROPERTY_LABELS.pull_request)}>
        {pullRequests.length === 0 ? (
          <NoneValue />
        ) : reading ? (
          <CappedGroup
            className="flex w-full min-w-0 flex-col items-start gap-1"
            label={PROPERTY_LABELS.pull_request.toLowerCase()}
            max={max}
            name="pull-requests"
          >
            {pullRequests.map((link) => (
              <GitHubLink key={link.url} link={link} />
            ))}
          </CappedGroup>
        ) : null}
      </Property>
      {otherLinks.length === 0 ? null : (
        <Property
          label={PROPERTY_LABELS.external_links}
          marks={rowMarks(PROPERTY_LABELS.external_links)}
        >
          {reading ? (
            <CappedGroup
              className="flex w-full min-w-0 flex-col items-start gap-1"
              label={PROPERTY_LABELS.external_links.toLowerCase()}
              max={max}
              name="links"
            >
              {otherLinks.map((link) => (
                <GitHubLink key={link.url} link={link} />
              ))}
            </CappedGroup>
          ) : null}
        </Property>
      )}
      <Property
        label={PROPERTY_LABELS.repository}
        marks={rowMarks(PROPERTY_LABELS.repository, "repository")}
      >
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1" ref={repoValue}>
          <RepoControl
            disabled={isClosed}
            inRow
            issueKey={issue.key}
            project={issue.project}
            projectsFreshness={EVENT_FRESH}
            repo={issue.repo}
            resolvedRepo={issue.resolved_repo}
          >
            {sayRepoFailure}
          </RepoControl>
        </div>
      </Property>
      <Property
        label={PROPERTY_LABELS.components}
        marks={rowMarks(PROPERTY_LABELS.components, "components")}
      >
        <div
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1"
          ref={componentPages.list}
        >
          <div className="contents" data-node-words="">
            <OpensDetailsOnRefusal row="components">
              <IssueComponentsLine inRow issue={issue} limit={componentPages.drawn} />
            </OpensDetailsOnRefusal>
          </div>
          <ListMoreControl
            more={componentPages.more(componentChips, {
              entry: (index) =>
                componentPages.list.current?.querySelectorAll(COMPONENT_CHIP)[index],
            })}
          />
        </div>
      </Property>
      <FilesRow issue={issue} max={max} />
    </PropertyGroup>
  );
}

function FilesRow({ issue, max }: { issue: IssueDetails; max: number }): ReactNode {
  const [open, setOpen] = useState(false);
  const list = useId();
  const artifacts = issue.artifacts ?? [];
  return (
    <Property label={PROPERTY_LABELS.files} marks={rowMarks(PROPERTY_LABELS.files)}>
      {artifacts.length === 0 ? (
        <NoneValue />
      ) : (
        <div className="flex min-w-0 flex-col items-start gap-1">
          <PaletteScope name="page">
            <TextButton
              aria-controls={open ? list : undefined}
              aria-expanded={open}
              aria-label={`${PROPERTY_LABELS.files} ${artifacts.length}`}
              onClick={() => setOpen((shown) => !shown)}
              wrap
              {...pageChrome}
            >
              <span {...authorText}>{artifacts.length}</span>
            </TextButton>
          </PaletteScope>
          {open ? (
            <div className="w-full" data-testid="issue-files" id={list}>
              <CappedGroup
                className="flex w-full min-w-0 flex-col"
                label={PROPERTY_LABELS.files.toLowerCase()}
                max={max}
                name="files"
              >
                {artifacts.map((artifact) => (
                  <Link
                    className={`grid w-full grid-cols-[16px_minmax(0,1fr)_auto] items-baseline gap-2 rounded-md p-1 text-sm ${pageInkText} ${pageRowHoverBg}`}
                    key={artifact.id}
                    to={buildIssuePath({ key: issue.key, kind: "artifact", slug: artifact.slug })}
                  >
                    <span aria-hidden="true" className={pageQuietText}>
                      <Sign
                        className="inline-block size-4 align-middle"
                        sign={artifactSign(artifact.kind)}
                      />
                    </span>
                    <span className="min-w-0 [overflow-wrap:anywhere]" {...authorText}>
                      {artifact.name}
                    </span>
                    <span className={`text-xs whitespace-nowrap ${pageQuietText}`} {...pageChrome}>
                      {FILE_WORDS[artifactSign(artifact.kind)]}
                      {artifact.versions === null || artifact.versions.length === 0 ? null : (
                        <span {...authorText}> v{artifact.versions.length}</span>
                      )}
                    </span>
                  </Link>
                ))}
              </CappedGroup>
            </div>
          ) : null}
        </div>
      )}
    </Property>
  );
}
