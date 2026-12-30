import { githubAddressURL, parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { ApiError, api, isFinalGitHubProxyError } from "../../api/client";
import {
  acceptGitHubPull,
  githubRecordNotice,
  githubRetryAt,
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
const RECORD_HEADER = "X-Dispatch-Record";
type RecordCompleteness = "whole" | "partial";

interface ListAnswer {
  readonly sources: Set<string>;
  kept: boolean;
  record?: RecordCompleteness;
}

// Every page request records a read start, so the next refresh waits out the floor from the last
// page of this one.
async function readEveryPage<T>(
  path: string,
  field: string,
  answer: ListAnswer,
  headers: Readonly<Record<string, string>>,
  recordStart: () => void
): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    recordStart();
    const response = await api.githubRest(`${path}${separator}per_page=${pageSize}&page=${page}`, {
      headers,
    });
    const retryAt = githubRetryAt(response);
    if (retryAt !== undefined && retryAt > Date.now()) {
      throw new ApiError(503, { code: "GITHUB_RATE_LIMITED" }, retryAt - Date.now());
    }
    const pageItems = ((await response.json()) as Record<string, unknown>)[field];
    if (!Array.isArray(pageItems)) {
      throw new Error(`GitHub answered ${path} with no ${field} list`);
    }
    answer.sources.add(response.headers.get(SOURCE_HEADER) ?? "");
    answer.kept ||= response.headers.has("Age");
    const record = response.headers.get(RECORD_HEADER);
    if (record === "partial" || (record === "whole" && answer.record === undefined)) {
      answer.record = record;
    }
    items.push(...(pageItems as T[]));
    if (pageItems.length < pageSize) return items;
  }
}

interface HeadLists {
  readonly checkRuns: CheckRun[];
  readonly kept: boolean;
  readonly mixed: boolean;
  readonly record: RecordCompleteness | undefined;
  readonly stored: boolean;
  readonly workflowRuns: WorkflowRun[];
}

// One refresh reads the check runs, then the workflow runs, every page once. It never reads a page
// again: a pass that got any page from Dispatch's stored record leaves its verification to a later
// refresh, which the scheduler starts once the floor allows.
async function readHeadChecks(
  repositoryPath: string,
  headSHA: string,
  headers: Readonly<Record<string, string>>,
  recordStart: () => void
): Promise<HeadLists> {
  const answer: ListAnswer = { sources: new Set<string>(), kept: false };
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs",
    answer,
    headers,
    recordStart
  );
  const workflowRuns = await readEveryPage<WorkflowRun>(
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs",
    answer,
    headers,
    recordStart
  );
  return {
    checkRuns,
    kept: answer.kept,
    mixed: answer.sources.size > 1,
    record: answer.record,
    stored: answer.sources.has(STORED_SOURCE),
    workflowRuns,
  };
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
        verifyPending: boolean;
        provisionalWhole: boolean;
        checkAtFloor: boolean;
      }>(queryKey);
      const gap = takeGitHubGap(client, queryKey);
      const notice = githubRecordNotice(client, queryKey);
      const freshNotice = notice !== undefined && notice.generation !== previous?.data?.noticeGeneration;
      const knownWhole = freshNotice ? notice.whole : previous?.data?.whole === true && !gap;
      const verify = previous?.data?.verifyPending === true;
      const checkAtFloor = !freshNotice && previous?.data?.checkAtFloor === true;
      const pinned = knownWhole || verify || checkAtFloor;
      const revalidate = verify || checkAtFloor || gap || (freshNotice && knownWhole) ||
        (previous !== undefined && (previous.data?.kept === true || previous.errorUpdatedAt > previous.dataUpdatedAt));
      const head = await readHeadChecks(
        `repos/${address?.owner}/${address?.name}`,
        headSHA ?? "",
        { ...(revalidate ? GITHUB_REVALIDATION_HEADERS : {}), ...(pinned ? { [SOURCE_HEADER]: GITHUB_SOURCE } : {}) },
        () => recordGitHubCheckListRead(client, queryKey)
      );
      const verifyPending = !pinned && (head.mixed || head.stored);
      const latestNotice = githubRecordNotice(client, queryKey);
      const newerNotice = latestNotice !== undefined && latestNotice.generation !== notice?.generation;
      const verifyWhole = !freshNotice && verify && previous?.data?.provisionalWhole === true;
      const whole = newerNotice ? latestNotice.whole : verifyWhole ? head.record === "whole" : knownWhole;
      const completeness = {
        whole,
        noticeGeneration: notice?.generation,
        verifyPending,
        provisionalWhole: verifyPending && head.stored && !head.mixed && !newerNotice,
        checkAtFloor: !newerNotice && (checkAtFloor || (verifyWhole && head.record === "partial")),
      };
      if (head.kept && previous?.data !== undefined) {
        return { ...previous.data, kept: true, ...completeness };
      }
      // Until the verification, a pass whose pages came from both sources keeps the card's verdict,
      // since its two lists may describe the head at different moments. With no verdict yet it shows
      // its own. A pass entirely from the stored record shows that record's verdict.
      if (verifyPending && head.mixed && previous?.data !== undefined) {
        return { verdict: previous.data.verdict, kept: false, ...completeness };
      }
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
      return { verdict, kept: head.kept, ...completeness };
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
