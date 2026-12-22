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
  name: string;
}

const pageSize = 100;

/** Every item of a paged GitHub list, read a page of `pageSize` at a time until a short page. */
async function readEveryPage<T>(path: string, field: string): Promise<T[]> {
  const items: T[] = [];
  for (let page = 1; ; page += 1) {
    const separator = path.includes("?") ? "&" : "?";
    const response = await api.githubRest(`${path}${separator}per_page=${pageSize}&page=${page}`);
    const pageItems = ((await response.json()) as Record<string, unknown>)[field];
    if (!Array.isArray(pageItems)) {
      throw new Error(`GitHub answered ${path} with no ${field} list`);
    }
    items.push(...(pageItems as T[]));
    if (pageItems.length < pageSize) return items;
  }
}

/**
 * The events whose workflow runs' checks GitHub evaluates for a pull request ("Checks from some
 * workflow jobs are not evaluated" in GitHub's troubleshooting-required-status-checks): a check
 * from a run any other event started (an inline review comment's, a `workflow_dispatch`) is left
 * out of the pull request's checks, so it neither blocks nor waits.
 */
const evaluatedEvents: Record<string, true> = {
  deployment: true,
  deployment_status: true,
  pull_request: true,
  pull_request_review: true,
  pull_request_target: true,
  push: true,
};

/** The id of the GitHub App that GitHub Actions runs as, the same on every repository (the
 *  server's `contracts.GithubActionsAppID`). */
const GITHUB_ACTIONS_APP_ID = 15368;

function checkKey(checkRun: CheckRun, workflow: WorkflowRun | undefined): string {
  if (workflow !== undefined) {
    return JSON.stringify(["workflow", checkRun.name, workflow.name, workflow.event]);
  }
  const appId = checkRun.app?.id ?? null;
  // The server's `contracts.GithubSuiteCanHold` tests a suite's App the same way: one that names no
  // App may be GitHub Actions'.
  const mayBeGitHubActions = appId === null || appId === GITHUB_ACTIONS_APP_ID;
  if (checkRun.check_suite && mayBeGitHubActions) {
    return JSON.stringify(["suite", checkRun.name, checkRun.check_suite.id]);
  }
  return JSON.stringify(["app", checkRun.name, appId]);
}

/**
 * The check runs GitHub's merge reads: for each check, only its newest run (the highest id). A
 * check is its name, workflow name and triggering event when its check suite is a workflow run's,
 * as `gh pr checks` keys it, so a run a newer run of the same event replaced no longer counts
 * while a failed run of one event still blocks beside a passing run of another; a workflow run's
 * check of an event GitHub does not evaluate is dropped. A run of GitHub Actions, or of no named
 * App, whose suite the workflow listing lacks is its name and suite: with its workflow unknown,
 * nothing says two such suites are one workflow's runs, so a newer success of one workflow hides
 * no failure of another. The cost falls the other way: while the listing lacks them, an older run
 * that a newer run of its own workflow replaced still counts, and so does a run of an event GitHub
 * does not evaluate, so either can show a failure or a wait GitHub does not count. Any other check
 * run (an external App's, or a run that names no suite) is its name and App.
 */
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

/** Whether `link` is a GitHub pull request, read from its address as `GitHubLink` draws it: the
 *  server stores a link the CLI or an agent sends with no kind as `url`, so a pull request linked
 *  that way is told by its address alone. */
export function isPullRequestLink(link: ExternalLink): boolean {
  return parseGitHubAddress(link.url)?.kind === "pull";
}

/**
 * One external link in today's issue header's Details, under Pull requests or Links. A GitHub
 * issue or pull request is shown as its number and title (the repository while the title is
 * unknown — loading, or no GitHub App installation for the repository), never as the raw address,
 * so it fits its row on a phone; the title is truncated and carried in full by the link's tooltip.
 * The link is one group: the number and the title (or the address), then a pull request's state
 * and its checks, which stay beside them.
 *
 * Inside `NoTooltips` (`components/tooltips.tsx`, the new issue page) no link carries a
 * `title`, so what the tooltip said is drawn instead: a GitHub
 * issue or pull request reads as `<owner>/<repo>#<n>` and its title, whole; while the title
 * loads, or when it could not be read, as its whole address; and when Dispatch holds no GitHub
 * token for the repository, as `<owner>/<repo>#<n>` and the sentence saying so. A link with no
 * GitHub reading is its whole address, and an unsafe link says so in words. Every text there
 * wraps with `[overflow-wrap:anywhere]`, not `break-all`, so a line breaks between words where
 * it can and cuts a word only where it cannot. There each colour is one of that page's: a link
 * is its ink with the underline, an unsafe address its quiet words, and the state and the
 * checks its label chips.
 *
 * `inline` draws the link on today's issue head and sidebar as words of its line, not as a
 * control (the design's Part 5, 21.2 rules 3 and 5). GitHub links wrap; other addresses are
 * cut at the cell and keep their whole address in the link's title.
 */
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
      const repositoryPath = `repos/${address?.owner}/${address?.name}`;
      // Check runs first: a workflow run exists before its check runs, so every suite in the
      // check-run list is in the workflow-run list read after it, unless GitHub's listing lags or
      // is cut short (`newestCheckRuns` keys such a run without its workflow).
      const allCheckRuns = await readEveryPage<CheckRun>(
        `${repositoryPath}/commits/${headSHA}/check-runs`,
        "check_runs"
      );
      const workflowRuns = await readEveryPage<WorkflowRun>(
        `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
        "workflow_runs"
      );
      const checkRuns = newestCheckRuns(allCheckRuns, workflowRuns);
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
      // Cut to its cell, so its title carries the whole address and why it is not a link: the
      // reader reads what was cut there, and it stays text no click opens (dispatch://INFRA-5200).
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
  // The reference (title, state) and the checks are separate lookups: a failed check-runs or
  // workflow-runs read shows the checks as unavailable, and never takes the title and state
  // already loaded.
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
      {/* Inside `NoTooltips` the state and the checks' result are values too, so neither chip
          keeps its width: each keeps `max-w-full` and breaks anywhere, as the reference beside
          them does. */}
      {state === undefined ? null : (
        <span
          className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-0.5 text-xs ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : pageLabelChip}`}
          {...page?.authorText}
        >
          {state}
        </span>
      )}
      {/* A checks read that failed says so where its result would stand, beside the title and the
          state it leaves in place, so a reader tells it from one that has not answered yet
          (dispatch://INFRA-5200). */}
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
