import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, isFinalGitHubProxyError } from "../../api/client";
import {
  acceptGitHubPull,
  acceptVerifiedWhole,
  githubRetryAt,
  pullAnswerNeedsRevalidation,
  takeGitHubGap,
  wholeHeadToVerify,
  useGitHubRecovery,
} from "../../api/github-recovery";
import { GITHUB, GITHUB_REVALIDATION_HEADERS, readGitHubQuery } from "../../api/queries";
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
  kept: boolean;
  observedHeadAt?: number | undefined;
  head?: { sha?: string };
  merged?: boolean;
  state: string;
  title: string;
  updated_at?: string;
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
  answer: { sources: Set<string>; kept: boolean; retryAt: number },
  headers: Readonly<Record<string, string>>
): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    const response = await api.githubRest(`${path}${separator}per_page=${pageSize}&page=${page}`, {
      headers,
    });
    answer.sources.add(response.headers.get(SOURCE_HEADER) ?? "");
    answer.kept ||= response.headers.has("Age");
    answer.retryAt = Math.max(answer.retryAt, githubRetryAt(response) ?? 0);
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
  readonly kept: boolean;
  readonly mixed: boolean;
  readonly retryAt: number;
  readonly workflowRuns: WorkflowRun[];
}

async function readHeadLists(
  repositoryPath: string,
  headSHA: string,
  headers: Readonly<Record<string, string>>
): Promise<HeadLists> {
  const answer = { sources: new Set<string>(), kept: false, retryAt: 0 };
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs",
    answer,
    headers
  );
  const workflowRuns = await readEveryPage<WorkflowRun>(
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs",
    answer,
    headers
  );
  return { checkRuns, kept: answer.kept, mixed: answer.sources.size > 1, retryAt: answer.retryAt, workflowRuns };
}

async function readHeadChecks(
  repositoryPath: string,
  headSHA: string,
  revalidate: boolean,
  verifyWhole: boolean
): Promise<HeadLists> {
  const head = await readHeadLists(
    repositoryPath,
    headSHA,
    { ...(revalidate ? GITHUB_REVALIDATION_HEADERS : {}), ...(verifyWhole ? { [SOURCE_HEADER]: GITHUB_SOURCE } : {}) }
  );
  return head.mixed
    ? readHeadLists(repositoryPath, headSHA, {
        ...GITHUB_REVALIDATION_HEADERS,
        [SOURCE_HEADER]: GITHUB_SOURCE,
      })
    : head;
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
  const client = useQueryClient();
  const page = usePageWords();
  const href = safeExternalHref(link.url);
  const address = parseGitHubAddress(link.url);
  const isPullRequest = address?.kind === "pull";
  const referenceKey = ["github-link", link.url] as const;
  const githubReference = useQuery({
    ...GITHUB,
    enabled: address !== undefined,
    queryKey: referenceKey,
    refetchOnMount: (query) => pullAnswerNeedsRevalidation(client, query.queryKey) ? "always" : true,
    queryFn: async (context) => {
      const response = await readGitHubQuery(
        context,
        `repos/${address?.owner}/${address?.name}/${isPullRequest ? "pulls" : "issues"}/${address?.number}`,
        isPullRequest
      );
      const data = (await response.json()) as Omit<GitHubReference, "kept" | "observedHeadAt">;
      const previous = context.client.getQueryData<GitHubReference>(context.queryKey);
      const observedHeadAt =
        previous !== undefined && previous.head?.sha !== data.head?.sha
          ? Date.now()
          : previous?.observedHeadAt;
      const kept = response.headers.has("Age");
      if (!kept && isPullRequest) {
        acceptGitHubPull(context.client, context.queryKey, {
          ...(data.head?.sha === undefined ? {} : { head: data.head.sha }),
          state: data.merged ? "merged" : data.state,
        });
      }
      return { ...data, kept, observedHeadAt, retryAt: githubRetryAt(response) };
    },
    retry: false,
  });
  const headSHA = isPullRequest ? githubReference.data?.head?.sha : undefined;
  const reference = githubReference.data;
  const state = isPullRequest && reference?.merged ? "merged" : reference?.state;
  const checksKey = ["github-link-checks", link.url, headSHA] as const;
  const checks = useQuery({
    ...GITHUB,
    enabled: headSHA !== undefined,
    queryKey: checksKey,
    refetchOnMount: (query) => pullAnswerNeedsRevalidation(client, query.queryKey) ? "always" : true,
    queryFn: async ({ client, queryKey }) => {
      const previous = client.getQueryState<{ kept: boolean }>(queryKey);
      const revalidate =
        previous !== undefined &&
        (previous.data?.kept === true || previous.errorUpdatedAt > previous.dataUpdatedAt);
      const query = client.getQueryCache().find({ queryKey, exact: true });
      const whole = wholeHeadToVerify(client, query);
      const head = await readHeadChecks(
        `repos/${address?.owner}/${address?.name}`,
        headSHA ?? "",
        takeGitHubGap(client, queryKey) || revalidate,
        whole !== undefined
      );
      const checkRuns = newestCheckRuns(head.checkRuns, head.workflowRuns);
      const pending = checkRuns.some(
        ({ conclusion, status }) => conclusion === null || status !== "completed"
      );
      const failed = checkRuns.some(({ conclusion }) =>
        ["action_required", "cancelled", "failure", "timed_out"].includes(conclusion ?? "")
      );
      const verdict = failed
        ? "failure"
        : pending
          ? "pending"
          : checkRuns.length > 0
            ? "success"
            : "no checks yet";
      if (query !== undefined && whole !== undefined && !head.kept && verdict !== "pending") {
        acceptVerifiedWhole(query, whole);
      }
      return { verdict, kept: head.kept, retryAt: head.retryAt };
    },
    retry: false,
  });
  useGitHubRecovery(referenceKey, address !== undefined);
  useGitHubRecovery(checksKey, headSHA !== undefined);
  const checksVerdict = checks.isError ? "unavailable" : checks.data?.verdict;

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
  const unavailable = reference === undefined && isFinalGitHubProxyError(githubReference.error);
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
      {isPullRequest && checksVerdict !== undefined ? (
        <span
          className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-0.5 text-xs ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : pageLabelChip}`}
          {...page?.pageChrome}
        >
          {page === null ? (
            <>checks: {checksVerdict}</>
          ) : (
            <>
              {page.CONTROL_LABELS.github_checks}:{" "}
              <span className="max-w-full [overflow-wrap:anywhere]" {...page.authorText}>
                {checksVerdict}
              </span>
            </>
          )}
        </span>
      ) : null}
    </a>
  );
}
