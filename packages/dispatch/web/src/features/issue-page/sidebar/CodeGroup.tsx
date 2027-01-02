import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { Sign } from "@legion/design/forms";
import { DisclosureButton, PaletteScope } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { issueQuery } from "../../../api/queries";
import { EVENT_FRESH } from "../../../api/query-client";
import type { IssueDetails } from "../../../api/types";
import { ListMoreControl } from "../../../components/ShowMore";
import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { pageRowHoverBg } from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { artifactSign } from "../../artifacts/artifact-signs";
import { GitHubLink, isPullRequestLink } from "../../issue/GitHubLink";
import {
  addSourcePath,
  COMPONENT_CHIP,
  type ComponentSources,
  componentChipIds,
  IssueComponentsLine,
} from "../../issue/IssueComponentsLine";
import { RepoControl, type RepoControlFailure } from "../../issue/RepoControl";
import { buildIssuePath } from "../../refs/page-routes";
import { DetailsErrorLine } from "../details-error";
import { NoValue, useGroupListPages } from "../details-leaves";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, FILE_WORDS, STATE_LINES } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { firstUsable } from "../usable-control";
import { closedStoppedNote, GROUP_TITLES, groupHeading, groupId, rowMarks } from "./group-parts";
import { OpensDetailsAt } from "./refusal-opens";

type RepoSource = { readonly kind: "issue"; readonly key: string } | { readonly kind: "project" };

function useRepoSource(issue: IssueDetails, reading: boolean): RepoSource | undefined {
  const client = useQueryClient();
  const inherited = issue.repo === null && issue.resolved_repo !== null;
  const walk = useQuery({
    enabled: reading && inherited && issue.parent !== null,
    queryFn: async (): Promise<RepoSource> => {
      const seen = new Set<string>([issue.key]);
      let next = issue.parent;
      while (next !== null && !seen.has(next)) {
        seen.add(next);
        const above = await client.fetchQuery({
          ...issueQuery(next),
          staleTime: Number.POSITIVE_INFINITY,
        });
        if (above.project === issue.project && above.repo !== null) {
          if (above.repo !== issue.resolved_repo) throw new Error("the issues above are stale");
          return { key: next, kind: "issue" };
        }
        next = above.parent;
      }
      return { kind: "project" };
    },
    queryKey: ["issue-repo-source", issue.key, issue.parent, issue.resolved_repo],
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (!inherited) return undefined;
  return issue.parent === null ? { kind: "project" } : walk.data;
}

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
  const pullRequestPages = useGroupListPages<HTMLDivElement>();
  const linkPages = useGroupListPages<HTMLDivElement>();
  const links = issue.external_links ?? [];
  const isPullRequest = (link: (typeof links)[number]) =>
    link.kind === "github_pr" || isPullRequestLink(link);
  const pullRequests = links.filter(isPullRequest);
  const otherLinks = links.filter((link) => !isPullRequest(link));
  const componentPages = useGroupListPages<HTMLDivElement>();
  const componentChips = componentChipIds(issue.components).length;
  const repoValue = useRef<HTMLDivElement>(null);
  const repoSource = useRepoSource(issue, reading);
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
  const sourcesRetry = useRetryHandOff(() =>
    firstUsable(
      ...(componentPages.list.current?.querySelectorAll<HTMLElement>(
        `a[href="${addSourcePath(issue.project)}"], button`
      ) ?? []),
      groupHeading("code")
    )
  );
  const saySources = (sources: ComponentSources): ReactNode =>
    sources.state === "none" ? (
      <span className={`w-full text-xs ${pageQuietText}`} {...pageChrome}>
        {STATE_LINES.components_no_source}{" "}
        <Link
          className={`dispatch-inline-link underline ${pageInkText}`}
          to={addSourcePath(issue.project)}
        >
          {CONTROL_LABELS.components_add_source}
        </Link>
      </span>
    ) : (
      <DetailsErrorLine
        error={sources.error}
        failure={sources.failure}
        message={STATE_LINES.architecture_sources_unreadable}
        onRetry={sources.retry}
        retrying={sources.retrying}
        {...sourcesRetry}
      />
    );
  return (
    <PropertyGroup fold={fold} id={groupId("code")} title={GROUP_TITLES.code}>
      <Property label={PROPERTY_LABELS.pull_request} marks={rowMarks(PROPERTY_LABELS.pull_request)}>
        {pullRequests.length === 0 ? (
          <NoValue />
        ) : reading ? (
          <div
            className="flex w-full min-w-0 flex-col items-start gap-1"
            ref={pullRequestPages.list}
          >
            {pullRequests.slice(0, pullRequestPages.drawn).map((link) => (
              <GitHubLink key={link.url} link={link} />
            ))}
            <ListMoreControl more={pullRequestPages.more(pullRequests.length)} />
          </div>
        ) : null}
      </Property>
      <Property
        label={PROPERTY_LABELS.external_links}
        marks={rowMarks(PROPERTY_LABELS.external_links)}
      >
        {otherLinks.length === 0 ? (
          <NoValue />
        ) : reading ? (
          <div className="flex w-full min-w-0 flex-col items-start gap-1" ref={linkPages.list}>
            {otherLinks.slice(0, linkPages.drawn).map((link) => (
              <GitHubLink key={link.url} link={link} />
            ))}
            <ListMoreControl more={linkPages.more(otherLinks.length)} />
          </div>
        ) : null}
      </Property>
      <Property
        label={PROPERTY_LABELS.repository}
        marks={rowMarks(PROPERTY_LABELS.repository, "repository")}
      >
        <div
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 any-pointer-coarse:py-1"
          ref={repoValue}
        >
          <RepoControl
            disabled={isClosed}
            inheritedWords={
              repoSource === undefined ? undefined : repoSource.kind === "project" ? (
                CONTROL_LABELS.repository_from_project
              ) : (
                <>
                  {CONTROL_LABELS.repository_from} <span {...authorText}>{repoSource.key}</span>
                </>
              )
            }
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
            <IssueComponentsLine
              inRow
              issue={issue}
              limit={componentPages.drawn}
              onAdd={componentPages.whole}
              whenRefused={<OpensDetailsAt row="components" />}
            >
              {saySources}
            </IssueComponentsLine>
          </div>
          <ListMoreControl
            more={componentPages.more(componentChips, {
              entry: (index) =>
                componentPages.list.current?.querySelectorAll(COMPONENT_CHIP)[index],
            })}
          />
        </div>
      </Property>
      <FilesRow issue={issue} />
    </PropertyGroup>
  );
}

function FilesRow({ issue }: { issue: IssueDetails }): ReactNode {
  const [open, setOpen] = useState(false);
  const filePages = useGroupListPages<HTMLDivElement>();
  const list = useId();
  const artifacts = issue.artifacts ?? [];
  return (
    <Property label={PROPERTY_LABELS.files} marks={rowMarks(PROPERTY_LABELS.files)}>
      {artifacts.length === 0 ? (
        <NoValue />
      ) : (
        <div className="flex min-w-0 flex-col items-start gap-1">
          <PaletteScope name="page">
            <DisclosureButton
              aria-controls={open ? list : undefined}
              aria-label={`${PROPERTY_LABELS.files} ${artifacts.length}`}
              onClick={() => setOpen((shown) => !shown)}
              open={open}
              size="page"
              {...pageChrome}
            >
              <span {...authorText}>{artifacts.length}</span>
            </DisclosureButton>
          </PaletteScope>
          {open ? (
            <div className="w-full" data-testid="issue-files" id={list}>
              <div className="flex w-full min-w-0 flex-col" ref={filePages.list}>
                {artifacts.slice(0, filePages.drawn).map((artifact) => (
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
                    <span className={`whitespace-nowrap ${pageQuietText}`} {...pageChrome}>
                      {FILE_WORDS[artifactSign(artifact.kind)]}
                      {artifact.versions === null || artifact.versions.length === 0 ? null : (
                        <span {...authorText}> v{artifact.versions.length}</span>
                      )}
                    </span>
                  </Link>
                ))}
              </div>
              <ListMoreControl more={filePages.more(artifacts.length)} />
            </div>
          ) : null}
        </div>
      )}
    </Property>
  );
}
