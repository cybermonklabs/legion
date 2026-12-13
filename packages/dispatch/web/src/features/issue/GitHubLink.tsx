import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { useTooltips } from "@legion/design/components/surface";
import { Tooltip } from "@legion/design/components/Tooltip";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { badgeLow } from "@legion/design/theme/classes";
import { linkHoverText, linkText, textMutedOnSurface } from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { api, isGitHubTokenUnavailable } from "../../api/client";
import { GITHUB } from "../../api/queries";
import type { ExternalLink } from "../../api/types";
import { usePageWords } from "../../components/tooltips";
import { safeExternalHref } from "../../lib/external-href";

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

/**
 * The check runs GitHub's merge reads: for each check, only its newest run (the highest id). A
 * check is its name, workflow name and triggering event when its check suite is a workflow run's,
 * as `gh pr checks` keys it, so a run a newer run of the same event replaced no longer counts
 * while a failed run of one event still blocks beside a passing run of another; a workflow run's
 * check of an event GitHub does not evaluate is dropped; any other check run (an external App's)
 * is its name and App.
 */
function newestCheckRuns(checkRuns: CheckRun[], workflowRuns: WorkflowRun[]): CheckRun[] {
  const workflowBySuite = new Map(workflowRuns.map((run) => [run.check_suite_id, run]));
  const newest = new Map<string, CheckRun>();
  for (const checkRun of checkRuns) {
    const workflow = checkRun.check_suite
      ? workflowBySuite.get(checkRun.check_suite.id)
      : undefined;
    if (workflow !== undefined && evaluatedEvents[workflow.event] !== true) continue;
    const key = JSON.stringify(
      workflow === undefined
        ? ["app", checkRun.name, checkRun.app?.id ?? null]
        : ["workflow", checkRun.name, workflow.name, workflow.event]
    );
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
 */
export function GitHubLink({ link }: { link: ExternalLink }): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const href = safeExternalHref(link.url);
  const address = parseGitHubAddress(link.url);
  const isPullRequest = address?.kind === "pull";
  const githubReference = useQuery({
    ...GITHUB,
    enabled: address !== undefined,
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
    enabled: headSHA !== undefined,
    queryKey: ["github-link-checks", link.url, headSHA],
    queryFn: async () => {
      const repositoryPath = `repos/${address?.owner}/${address?.name}`;
      // Check runs first: a workflow run exists before its check runs, so every suite in the
      // check-run list is in the workflow-run list read after it.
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

  if (href === null) {
    return page === null ? (
      // Cut to its cell, so its title carries the whole address and why it is not a link: the
      // reader reads what was cut there, and it stays text no click opens (dispatch://INFRA-5200).
      <Tooltip content={`Unsafe external link, not opened: ${link.url}`}>
        {/* biome-ignore lint/a11y/noNoninteractiveTabindex: an unsafe address stays text, so no link or other existing control owns its whole address and reason. */}
        <span
          className={`inline-block max-w-[min(18ch,100%)] truncate type-body sm:max-w-[min(32ch,100%)] ${textMutedOnSurface}`}
          tabIndex={tooltips ? 0 : undefined}
        >
          {link.url}
        </span>
      </Tooltip>
    ) : (
      <span className="inline-block type-body text-text-muted" {...page.pageChrome}>
        <span className="max-w-full [overflow-wrap:anywhere]" {...page.authorText}>
          {link.url}
        </span>
        <span className="ml-1">({page.CONTROL_LABELS.external_link_unsafe})</span>
      </span>
    );
  }
  if (address === undefined) {
    return page === null ? (
      <Tooltip content={link.url}>
        <a
          className={`inline-block max-w-[min(18ch,100%)] truncate type-body underline sm:max-w-[min(32ch,100%)] ${linkText} ${linkHoverText}`}
          href={href}
        >
          <TruncatedText>{link.url}</TruncatedText>
        </a>
      </Tooltip>
    ) : (
      <a
        className="inline-block max-w-full type-body text-text underline [overflow-wrap:anywhere]"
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
  const unavailable = reference === undefined && isGitHubTokenUnavailable(githubReference.error);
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
    <Tooltip content={tooltips ? linkTitle : undefined}>
      <a
        className={`inline-flex max-w-full ${page === null ? `items-center gap-2 type-body underline ${linkText} ${linkHoverText}` : "flex-wrap items-center gap-2 type-body text-text underline"}`}
        href={href}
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
        {/* Values wrap on the tooltip-free page rather than keeping a chip's width. */}
        {state === undefined ? null : (
          <span
            className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-1 type-meta ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : "border-border bg-surface text-text-muted"}`}
            {...page?.authorText}
          >
            {state}
          </span>
        )}
        {/* A failed checks read leaves the loaded reference title and state in place. */}
        {isPullRequest && (checks.isError || checks.data !== undefined) ? (
          <span
            className={`${page === null ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-1 type-meta ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : "border-border bg-surface text-text-muted"}`}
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
    </Tooltip>
  );
}
