import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { api, isFinalGitHubProxyError } from "../../api/client";
import { GITHUB } from "../../api/queries";
import type { ExternalLink } from "../../api/types";
import { dsTextAction } from "../../components/design-controls";
import { TruncatedText } from "../../components/TruncatedText";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { safeExternalHref } from "../../lib/external-href";
import { badgeLow, pageLabelChip } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  pageInkText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";

interface GitHubReference {
  head?: { sha?: string };
  merged?: boolean;
  state: string;
  title: string;
}

interface CheckRun {
  app?: { id: number } | null;
  check_suite?: { id: number } | null;
  conclusion: string | null;
  id: number;
  name: string;
  status: string;
}

interface WorkflowRun {
  check_suite_id: number;
  event: string;
  path: string;
}

const pageSize = 100;

// The GitHub proxy answers a head's lists from Dispatch's stored CI record or from GitHub, and says
// which in this header. A read whose answers came from both is read again with every request
// pinned to GitHub by the same header, since the two sources may list the head at different
// moments.
const SOURCE_HEADER = "X-Dispatch-Source";
const GITHUB_SOURCE = "github";

async function readEveryPage<T>(
  path: string,
  field: string,
  sources: Set<string>,
  pinned: boolean
): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    const response = await api.githubRest(
      `${path}${separator}per_page=${pageSize}&page=${page}`,
      pinned ? { headers: { [SOURCE_HEADER]: GITHUB_SOURCE } } : {}
    );
    sources.add(response.headers.get(SOURCE_HEADER) ?? "");
    const pageItems = ((await response.json()) as Record<string, unknown>)[field];
    if (!Array.isArray(pageItems)) {
      throw new Error(`GitHub answered ${path} with no ${field} list`);
    }
    items.push(...(pageItems as T[]));
    if (pageItems.length < pageSize) return items;
  }
}

interface HeadLists {
  readonly checkRuns: CheckRun[];
  readonly mixed: boolean;
  readonly workflowRuns: WorkflowRun[];
}

async function readHeadLists(
  repositoryPath: string,
  headSHA: string,
  pinned: boolean
): Promise<HeadLists> {
  const sources = new Set<string>();
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs",
    sources,
    pinned
  );
  const workflowRuns = await readEveryPage<WorkflowRun>(
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs",
    sources,
    pinned
  );
  return { checkRuns, mixed: sources.size > 1, workflowRuns };
}

async function readHeadChecks(repositoryPath: string, headSHA: string): Promise<HeadLists> {
  const head = await readHeadLists(repositoryPath, headSHA, false);
  return head.mixed ? readHeadLists(repositoryPath, headSHA, true) : head;
}

const evaluatedEvents: Record<string, true> = {
  deployment: true,
  deployment_status: true,
  pull_request: true,
  pull_request_review: true,
  pull_request_target: true,
  push: true,
};

const GITHUB_ACTIONS_APP_ID = 15368;

function checkKey(checkRun: CheckRun, workflow: WorkflowRun | undefined): string {
  if (workflow !== undefined) {
    return JSON.stringify(["workflow", checkRun.name, workflow.path, workflow.event]);
  }
  const appId = checkRun.app?.id ?? null;
  const mayBeGitHubActions = appId === null || appId === GITHUB_ACTIONS_APP_ID;
  if (checkRun.check_suite && mayBeGitHubActions) {
    return JSON.stringify(["suite", checkRun.name, checkRun.check_suite.id]);
  }
  return JSON.stringify(["app", checkRun.name, appId]);
}

function newestCheckRuns(checkRuns: CheckRun[], workflowRuns: WorkflowRun[]): CheckRun[] {
  const workflowBySuite = new Map(workflowRuns.map((run) => [run.check_suite_id, run]));
  const newest = new Map<string, CheckRun>();
  for (const checkRun of checkRuns) {
    const workflow = checkRun.check_suite
      ? workflowBySuite.get(checkRun.check_suite.id)
      : undefined;
    if (workflow !== undefined && evaluatedEvents[workflow.event] !== true) continue;
    const key = checkKey(checkRun, workflow);
    const kept = newest.get(key);
    if (kept === undefined || checkRun.id > kept.id) newest.set(key, checkRun);
  }
  return [...newest.values()];
}

export function isPullRequestLink(link: ExternalLink): boolean {
  return parseGitHubAddress(link.url)?.kind === "pull";
}

export function GitHubLink({
  deferDetails = false,
  inline = false,
  knownState,
  link,
}: {
  deferDetails?: boolean;
  inline?: boolean;
  knownState?: "open" | "merged" | "closed";
  link: ExternalLink;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const words = inline && page === null;
  const href = safeExternalHref(link.url);
  const address = parseGitHubAddress(link.url);
  const isPullRequest = address?.kind === "pull";
  const [requested, setRequested] = useState<string>();
  const askedForDetails = requested === link.url;
  const readDetails = !deferDetails || askedForDetails;
  const client = useQueryClient();
  const githubReference = useQuery({
    ...GITHUB,
    enabled: readDetails && address !== undefined,
    queryKey: ["github-link", link.url],
    queryFn: async () => {
      const response = await api.githubRest(
        `repos/${address?.owner}/${address?.name}/${isPullRequest ? "pulls" : "issues"}/${address?.number}`
      );
      return (await response.json()) as GitHubReference;
    },
    retry: false,
  });
  const headSHA = isPullRequest ? githubReference.data?.head?.sha : undefined;
  const checks = useQuery({
    ...GITHUB,
    enabled: readDetails && headSHA !== undefined,
    queryKey: ["github-link-checks", link.url, headSHA],
    queryFn: async () => {
      const head = await readHeadChecks(`repos/${address?.owner}/${address?.name}`, headSHA ?? "");
      const checkRuns = newestCheckRuns(head.checkRuns, head.workflowRuns);
      if (
        checkRuns.some(({ conclusion }) =>
          ["action_required", "cancelled", "failure", "timed_out"].includes(conclusion ?? "")
        )
      ) {
        return "failure";
      }
      if (
        checkRuns.some(({ conclusion, status }) => conclusion === null || status !== "completed")
      ) {
        return "pending";
      }
      return "success";
    },
    retry: false,
  });

  if (words) {
    if (href === null) {
      return (
        <span
          className={`[overflow-wrap:anywhere] ${textMutedOnSurface}`}
          title={`Unsafe external link, not opened: ${link.url}`}
        >
          {link.url}
        </span>
      );
    }
    if (address === undefined) {
      return (
        <a
          className={`dispatch-inline-link underline ${linkText} ${linkHoverText}`}
          href={href}
          title={link.url}
        >
          <span className="inline-block max-w-[min(18ch,100%)] truncate align-bottom sm:max-w-[min(32ch,100%)]">
            {link.url}
          </span>
        </a>
      );
    }
  }
  if (href === null) {
    return page === null ? (
      <span
        className={`inline-block max-w-[min(18ch,100%)] truncate text-sm sm:max-w-[min(32ch,100%)] ${textMutedOnSurface}`}
        title={`Unsafe external link, not opened: ${link.url}`}
      >
        {link.url}
      </span>
    ) : (
      <span className={`inline-block text-sm ${pageQuietText}`} {...page.pageChrome}>
        <span className="max-w-full [overflow-wrap:anywhere]" {...page.authorText}>
          {link.url}
        </span>
        <span className="ml-1">({page.CONTROL_LABELS.external_link_unsafe})</span>
      </span>
    );
  }
  if (address === undefined) {
    return page === null ? (
      <a
        className={`inline-block max-w-[min(18ch,100%)] truncate text-sm underline sm:max-w-[min(32ch,100%)] ${linkText} ${linkHoverText}`}
        href={href}
        title={link.url}
      >
        <TruncatedText>{link.url}</TruncatedText>
      </a>
    ) : (
      <a
        className={`inline-block max-w-full text-sm underline [overflow-wrap:anywhere] ${pageInkText}`}
        href={href}
        {...page.authorText}
      >
        {link.url}
      </a>
    );
  }
  const repository = `${address.owner}/${address.name}`;
  const number = `#${address.number}`;
  const reference = githubReference.isError ? undefined : githubReference.data;
  const unavailable = reference === undefined && isFinalGitHubProxyError(githubReference.error);
  const liveState = isPullRequest && reference?.merged ? "merged" : reference?.state;
  const state = readDetails ? (liveState ?? knownState) : (knownState ?? liveState);
  const linkTitle = unavailable
    ? "GitHub details are unavailable for this repository."
    : reference === undefined
      ? link.url
      : `${repository}${number}: ${reference.title}`;
  const cachedDetails = reference !== undefined;
  const detailsLabel = askedForDetails
    ? githubReference.isFetching || checks.isFetching
      ? "Loading GitHub details"
      : githubReference.isError
        ? "GitHub details unavailable"
        : "GitHub details shown"
    : cachedDetails
      ? "Refresh GitHub details"
      : "Show GitHub details";
  if (words) {
    const chip = `ml-2 rounded-full px-2 text-xs whitespace-nowrap ${badgeLow.bg} ${badgeLow.text}`;
    return (
      <>
        <a
          className={`dispatch-inline-link underline [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
          href={href}
          title={tooltips ? linkTitle : undefined}
        >
          <span className="font-medium">
            {repository}
            <span>{number}</span>
          </span>
          {reference === undefined ? null : <> {reference.title}</>}
        </a>
        {state === undefined ? null : <span className={chip}>{state}</span>}
        {isPullRequest && (checks.isError || checks.data !== undefined) ? (
          <span className={chip}>checks: {checks.isError ? "unavailable" : checks.data}</span>
        ) : null}
        {deferDetails ? (
          <button
            aria-disabled={askedForDetails}
            aria-label={`${detailsLabel} for ${repository}${number}`}
            className={`${dsTextAction} ml-2 rounded-md px-1 underline`}
            onClick={
              askedForDetails
                ? undefined
                : () => {
                    void client.invalidateQueries({
                      queryKey: ["github-link", link.url],
                      refetchType: "none",
                    });
                    void client.invalidateQueries({
                      queryKey: ["github-link-checks", link.url],
                      refetchType: "none",
                    });
                    setRequested(link.url);
                  }
            }
            type="button"
          >
            {detailsLabel}
          </button>
        ) : null}
      </>
    );
  }
  return (
    // The parts wrap on both pages: today's page draws the link in the sidebar's column (the
    // design's 11.2, Code), 312 px wide at 360 px and 384 px in the review margin, where the
    // repository and number, the title, the state and the checks on one unbroken line ran past
    // the column and the window (the layout rule's 2 and 4; `layout-rule.stub.e2e.ts`).
    <a
      className={`inline-flex max-w-full flex-wrap items-center gap-2 text-sm underline ${page === null ? `${linkText} ${linkHoverText}` : pageInkText}`}
      href={href}
      title={tooltips ? linkTitle : undefined}
    >
      {page === null ? (
        <>
          {/* One link that names the pull request whole, `owner/repo#N`, as the new page draws
              it (the design's 11.1 row 5, 21.2 rule 5; step 9's review, fix 23): the
              repository and the number come from the address, so the link names it before the
              live read answers, and the title stands beside it once that read lands. Today's
              page drew the number alone, with the repository in the title's place while the
              read was out. The number keeps a text of its own, as the new page's does, so a
              reader of the link finds the repository and the number each as it is. */}
          <span className="shrink-0 font-medium">
            {repository}
            <span>{number}</span>
          </span>
          {reference === undefined ? null : (
            <TruncatedText className="max-w-[18ch] sm:max-w-[32ch]">
              {reference.title}
            </TruncatedText>
          )}
        </>
      ) : reference === undefined && !unavailable ? (
        <span className="min-w-0 [overflow-wrap:anywhere]" {...page.authorText}>
          {link.url}
        </span>
      ) : (
        <>
          <span className="min-w-0 font-medium [overflow-wrap:anywhere]" {...page.authorText}>
            {`${repository}${number}`}
          </span>
          {reference === undefined ? (
            <span className="min-w-0 [overflow-wrap:anywhere]" {...page.pageChrome}>
              {page.STATE_LINES.github_unreadable}
            </span>
          ) : (
            <span className="min-w-0 [overflow-wrap:anywhere]" {...page.authorText}>
              {reference.title}
            </span>
          )}
        </>
      )}
      {}
      {state === undefined ? null : (
        <span
          className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-0.5 text-xs ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : pageLabelChip}`}
          {...page?.authorText}
        >
          {state}
        </span>
      )}
      {}
      {isPullRequest && (checks.isError || checks.data !== undefined) ? (
        <span
          className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-0.5 text-xs ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : pageLabelChip}`}
          {...page?.pageChrome}
        >
          {page === null ? (
            <>checks: {checks.isError ? "unavailable" : checks.data}</>
          ) : (
            <>
              {page.CONTROL_LABELS.github_checks}:{" "}
              <span className="max-w-full [overflow-wrap:anywhere]" {...page.authorText}>
                {checks.isError ? "unavailable" : checks.data}
              </span>
            </>
          )}
        </span>
      ) : null}
    </a>
  );
}
