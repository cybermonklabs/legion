import { githubAddressURL, parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, api, isFinalGitHubProxyError } from "../../api/client";
import {
  acceptGitHubPull,
  githubRetryAt,
  githubRecordNotice,
  recordGitHubCheckListRead,
  takeGitHubGap,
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

const SOURCE_HEADER = "X-Dispatch-Source";
const GITHUB_SOURCE = "github";
const STORED_SOURCE = "stored";

interface HeadPage {
  readonly source: string;
  readonly kept: boolean;
  readonly items: unknown[];
}

interface ListAnswer {
  readonly sources: Set<string>;
  kept: boolean;
  stopped: boolean;
}

// Every page request that goes out records a read start, so the next refresh waits out the floor
// from the last page of this one. A page reused from this refresh records nothing. A page that did
// not come from Dispatch's stored record is kept for reuse in the rest of the refresh.
async function readEveryPage<T>(
  path: string,
  field: string,
  answer: ListAnswer,
  headers: Readonly<Record<string, string>>,
  githubPages: Map<string, HeadPage>,
  recordStart: () => void,
  stopAtStored = false
): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    const url = `${path}${separator}per_page=${pageSize}&page=${page}`;
    let result = githubPages.get(url);
    if (result === undefined) {
      recordStart();
      const response = await api.githubRest(url, { headers });
      const retryAt = githubRetryAt(response);
      if (retryAt !== undefined && retryAt > Date.now()) {
        throw new ApiError(503, { code: "GITHUB_RATE_LIMITED" }, retryAt - Date.now());
      }
      const pageItems = ((await response.json()) as Record<string, unknown>)[field];
      if (!Array.isArray(pageItems)) {
        throw new Error(`GitHub answered ${path} with no ${field} list`);
      }
      result = {
        source: response.headers.get(SOURCE_HEADER) ?? "",
        kept: response.headers.has("Age"),
        items: pageItems,
      };
      if (result.source !== STORED_SOURCE) githubPages.set(url, result);
    }
    answer.sources.add(result.source);
    answer.kept ||= result.kept;
    if (stopAtStored && result.source === STORED_SOURCE) {
      answer.stopped = true;
      return items;
    }
    items.push(...(result.items as T[]));
    if (result.items.length < pageSize) return items;
  }
}

interface HeadLists {
  readonly checkRuns: CheckRun[];
  readonly kept: boolean;
  readonly mixed: boolean;
  readonly stored: boolean;
  readonly workflowRuns: WorkflowRun[];
}

// A first pass ends at the first check-run page from Dispatch's stored record, before any workflow
// page, and verification reads the lists from GitHub. A first pass that did not stop kept every
// check-run page, so verification fetches no check-run page after a workflow page it reuses. So
// every workflow page a verdict uses was read after every check-run page it uses, and the proxy's
// invalidation of workflow answers on a changed check-run answer reaches each workflow page the
// verdict reads.
async function readHeadLists(
  repositoryPath: string,
  headSHA: string,
  headers: Readonly<Record<string, string>>,
  githubPages: Map<string, HeadPage>,
  recordStart: () => void,
  firstPass: boolean
): Promise<HeadLists> {
  const answer: ListAnswer = { sources: new Set<string>(), kept: false, stopped: false };
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs",
    answer,
    headers,
    githubPages,
    recordStart,
    firstPass
  );
  const workflowRuns = answer.stopped ? [] : await readEveryPage<WorkflowRun>(
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs",
    answer,
    headers,
    githubPages,
    recordStart
  );
  return {
    checkRuns,
    kept: answer.kept,
    mixed: answer.sources.size > 1,
    stored: answer.sources.has(STORED_SOURCE),
    workflowRuns,
  };
}

async function readHeadChecks(
  repositoryPath: string,
  headSHA: string,
  revalidate: boolean,
  verifyWhole: boolean,
  recordStart: () => void
): Promise<HeadLists> {
  const githubPages = new Map<string, HeadPage>();
  const head = await readHeadLists(
    repositoryPath,
    headSHA,
    { ...(revalidate ? GITHUB_REVALIDATION_HEADERS : {}), ...(verifyWhole ? { [SOURCE_HEADER]: GITHUB_SOURCE } : {}) },
    githubPages,
    recordStart,
    true
  );
  if (!head.mixed && !head.stored) return head;
  const verified = await readHeadLists(repositoryPath, headSHA, {
    ...GITHUB_REVALIDATION_HEADERS,
    [SOURCE_HEADER]: GITHUB_SOURCE,
  }, githubPages, recordStart, false);
  return { ...verified, stored: head.stored && !head.mixed };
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
  const cacheURL = isPullRequest
    ? githubAddressURL({ ...address, owner: address.owner.toLowerCase(), name: address.name.toLowerCase() })
    : link.url;
  const referenceKey = ["github-link", cacheURL] as const;
  const githubReference = useQuery({
    ...GITHUB,
    queryKey: referenceKey,
    queryFn: async (context) => {
      const response = await readGitHubQuery(
        context,
        `repos/${address?.owner}/${address?.name}/${isPullRequest ? "pulls" : "issues"}/${address?.number}`,
        isPullRequest
      );
      const data = (await response.json()) as Omit<GitHubReference, "kept">;
      const kept = response.headers.has("Age");
      if (!kept && isPullRequest) {
        acceptGitHubPull(context.client, context.queryKey, {
          ...(data.head?.sha === undefined ? {} : { head: data.head.sha }),
          state: data.merged ? "merged" : data.state,
        });
      }
      return { ...data, kept, retryAt: githubRetryAt(response) };
    },
    retry: false,
  });
  const headSHA = isPullRequest ? githubReference.data?.head?.sha : undefined;
  const reference = githubReference.data;
  const state = isPullRequest && reference?.merged ? "merged" : reference?.state;
  const checksKey = ["github-link-checks", cacheURL, headSHA] as const;
  const checks = useQuery({
    ...GITHUB,
    queryKey: checksKey,
    queryFn: async ({ client, queryKey }) => {
      const previous = client.getQueryState<{
        kept: boolean;
        whole: boolean;
        verdict: string;
        noticeGeneration: number | undefined;
      }>(queryKey);
      const gap = takeGitHubGap(client, queryKey);
      const notice = githubRecordNotice(client, queryKey);
      const freshNotice = notice !== undefined && notice.generation !== previous?.data?.noticeGeneration;
      const knownWhole = freshNotice ? notice.whole : previous?.data?.whole === true && !gap;
      const revalidate = gap || (freshNotice && knownWhole) ||
        (previous !== undefined && (previous.data?.kept === true || previous.errorUpdatedAt > previous.dataUpdatedAt));
      const head = await readHeadChecks(
        `repos/${address?.owner}/${address?.name}`,
        headSHA ?? "",
        revalidate,
        knownWhole,
        () => recordGitHubCheckListRead(client, queryKey)
      );
      const latestNotice = githubRecordNotice(client, queryKey);
      const whole = latestNotice !== undefined && latestNotice.generation !== notice?.generation
        ? latestNotice.whole
        : knownWhole || head.stored;
      const noticeGeneration = notice?.generation;
      if (head.kept && previous?.data !== undefined) return { ...previous.data, kept: true, whole, noticeGeneration };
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
      return { verdict, kept: head.kept, whole, noticeGeneration };
    },
    retry: false,
  });
  useGitHubRecovery(referenceKey, address !== undefined, isPullRequest);
  useGitHubRecovery(checksKey, headSHA !== undefined, true);
  const checksVerdict = checks.data?.verdict ?? (checks.isError ? "unavailable" : undefined);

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
