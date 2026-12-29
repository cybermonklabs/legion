import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { type QueryFunctionContext, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { isFinalGitHubProxyError } from "../../api/client";
import {
  GITHUB,
  githubQueryNeedsRevalidation,
  readGitHubQuery,
  withGitHubChecksRevalidation,
} from "../../api/queries";
import type { ExternalLink } from "../../api/types";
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
  context: QueryFunctionContext,
  path: string,
  field: string,
  sources: Set<string>,
  headers?: Readonly<Record<string, string>>
): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    const response = await readGitHubQuery(
      context,
      `${path}${separator}per_page=${pageSize}&page=${page}`,
      headers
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
  context: QueryFunctionContext,
  repositoryPath: string,
  headSHA: string,
  headers?: Readonly<Record<string, string>>
): Promise<HeadLists> {
  const sources = new Set<string>();
  const checkRuns = await readEveryPage<CheckRun>(
    context,
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs",
    sources,
    headers
  );
  const workflowRuns = await readEveryPage<WorkflowRun>(
    context,
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs",
    sources,
    headers
  );
  return { checkRuns, mixed: sources.size > 1, workflowRuns };
}

async function readHeadChecks(
  context: QueryFunctionContext,
  repositoryPath: string,
  headSHA: string
): Promise<HeadLists> {
  return withGitHubChecksRevalidation(context, async (headers) => {
    const head = await readHeadLists(context, repositoryPath, headSHA, headers);
    if (!head.mixed) return head;
    return readHeadLists(context, repositoryPath, headSHA, {
      ...headers,
      [SOURCE_HEADER]: GITHUB_SOURCE,
    });
  });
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

export function GitHubLink({ link }: { link: ExternalLink }): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const href = safeExternalHref(link.url);
  const address = parseGitHubAddress(link.url);
  const isPullRequest = address?.kind === "pull";
  const checksKey = ["github-link-checks", link.url] as const;
  const githubReference = useQuery({
    ...GITHUB,
    enabled: address !== undefined,
    queryKey: ["github-link", link.url],
    queryFn: async (context) => {
      const revalidate = isPullRequest && githubQueryNeedsRevalidation(context);
      const { client, queryKey } = context;
      const previousHead = client.getQueryData<GitHubReference>(queryKey)?.head?.sha;
      const response = await readGitHubQuery(
        context,
        `repos/${address?.owner}/${address?.name}/${isPullRequest ? "pulls" : "issues"}/${address?.number}`
      );
      const reference = (await response.json()) as GitHubReference;
      const nextHead = reference.head?.sha;
      if (revalidate && nextHead !== undefined && nextHead !== previousHead) {
        client
          .getQueryCache()
          .build(client, { ...GITHUB, queryKey: [...checksKey, nextHead] })
          .invalidate();
      }
      return reference;
    },
    retry: false,
  });
  const headSHA = isPullRequest ? githubReference.data?.head?.sha : undefined;
  const checks = useQuery({
    ...GITHUB,
    enabled: headSHA !== undefined,
    queryKey: [...checksKey, headSHA],
    queryFn: async (context) => {
      const head = await readHeadChecks(
        context,
        `repos/${address?.owner}/${address?.name}`,
        headSHA ?? ""
      );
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
  const state =
    reference === undefined
      ? undefined
      : isPullRequest && reference.merged
        ? "merged"
        : reference.state;
  const linkTitle = unavailable
    ? "GitHub details are unavailable for this repository."
    : reference === undefined
      ? link.url
      : `${repository}${number}: ${reference.title}`;
  return (
    <a
      className={`inline-flex max-w-full ${page === null ? `items-center gap-2 text-sm underline ${linkText} ${linkHoverText}` : `flex-wrap items-center gap-2 text-sm underline ${pageInkText}`}`}
      href={href}
      title={tooltips ? linkTitle : undefined}
    >
      {page === null ? (
        <>
          <span className="shrink-0 font-medium">{number}</span>
          <TruncatedText className="max-w-[18ch] sm:max-w-[32ch]">
            {reference === undefined ? repository : reference.title}
          </TruncatedText>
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
