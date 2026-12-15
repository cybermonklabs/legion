import type { CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
import { type GitHubAddress, parseGitHubAddress } from "@legion/contracts/github-addresses";
import { skipToken, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, isGitHubTokenUnavailable } from "../../api/client";
import { GITHUB, githubReferenceQuery } from "../../api/queries";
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

interface CheckRun {
  app?: { id: number } | null;
  check_suite?: { id: number } | null;
  conclusion: string | null;
  id: number;
  name: string;
  status: string;
  /** A run of Dispatch's copy's whose two completed observations differ, with no read of GitHub
   *  that settled them: its conclusion is not known. GitHub's own runs carry none. */
  unresolved?: boolean;
}

/** The workflow run a check suite is, as a check is keyed by it: the event that started it, and
 *  its workflow's name where that is known. */
interface SuiteWorkflow {
  readonly event: string;
  readonly name?: string;
}

interface WorkflowRun {
  check_suite_id: number;
  event: string;
  name: string;
}

type ChecksVerdict = "failure" | "pending" | "success";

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
 * is its name and App. A suite whose workflow's name `workflowBySuite` does not hold is keyed by
 * its event alone, which keys the checks as their names would only where
 * `workflowNamesSplitNone` holds.
 */
function newestCheckRuns(
  checkRuns: readonly CheckRun[],
  workflowBySuite: ReadonlyMap<number, SuiteWorkflow>
): CheckRun[] {
  const newest = new Map<string, CheckRun>();
  for (const checkRun of checkRuns) {
    const workflow = checkRun.check_suite
      ? workflowBySuite.get(checkRun.check_suite.id)
      : undefined;
    if (workflow !== undefined && evaluatedEvents[workflow.event] !== true) continue;
    const key = JSON.stringify(
      workflow === undefined
        ? ["app", checkRun.name, checkRun.app?.id ?? null]
        : ["workflow", checkRun.name, workflow.name ?? null, workflow.event]
    );
    const kept = newest.get(key);
    if (kept === undefined || checkRun.id > kept.id) newest.set(key, checkRun);
  }
  return [...newest.values()];
}

/** Whether no check name of one evaluated event is in two workflow runs' suites. Only there do
 *  the workflows' names split no check that their events key alike: the same name in two suites
 *  is one workflow's newer run beside its older one where both runs are one workflow's, and two
 *  checks that each count where the workflows differ. */
function workflowNamesSplitNone(
  checkRuns: readonly CheckRun[],
  workflowBySuite: ReadonlyMap<number, SuiteWorkflow>
): boolean {
  const suiteOfCheck = new Map<string, number>();
  for (const { check_suite, name } of checkRuns) {
    if (!check_suite) continue;
    const workflow = workflowBySuite.get(check_suite.id);
    if (workflow === undefined || evaluatedEvents[workflow.event] !== true) continue;
    const check = JSON.stringify([name, workflow.event]);
    const suite = suiteOfCheck.get(check);
    if (suite !== undefined && suite !== check_suite.id) return false;
    suiteOfCheck.set(check, check_suite.id);
  }
  return true;
}

/** The checks' one verdict: a failure where any counted run failed, else pending where any has
 *  not concluded, else success. */
function verdictOf(checkRuns: readonly CheckRun[]): ChecksVerdict {
  if (
    checkRuns.some(({ conclusion }) =>
      ["action_required", "cancelled", "failure", "timed_out"].includes(conclusion ?? "")
    )
  ) {
    return "failure";
  }
  if (checkRuns.some(({ conclusion, status }) => conclusion === null || status !== "completed")) {
    return "pending";
  }
  return "success";
}

/** Every workflow run GitHub holds at `headSHA`, by its check suite. */
async function workflowRunsAt(
  repositoryPath: string,
  headSHA: string
): Promise<Map<number, WorkflowRun>> {
  const workflowRuns = await readEveryPage<WorkflowRun>(
    `${repositoryPath}/actions/runs?head_sha=${headSHA}`,
    "workflow_runs"
  );
  return new Map(workflowRuns.map((run) => [run.check_suite_id, run]));
}

/** The checks' verdict as GitHub answers it, read whole. */
async function checksFromGitHub(repositoryPath: string, headSHA: string): Promise<ChecksVerdict> {
  // Check runs first: a workflow run exists before its check runs, so every suite in the
  // check-run list is in the workflow-run list read after it.
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs"
  );
  return verdictOf(newestCheckRuns(checkRuns, await workflowRunsAt(repositoryPath, headSHA)));
}

/**
 * The checks' verdict from Dispatch's copy of the head's CI evidence, or `undefined` where the
 * copy cannot give the verdict GitHub would. It gives one only for a head whose newest revision a
 * whole read of GitHub made (`complete`) and at which every check had finished (`settled`): the
 * copy proves no pass short of both, and while a check runs, the copy can trail GitHub. It gives
 * none either where a check it counts is unresolved, where it counts no check, or where the
 * verdict is still pending. Its runs are keyed as GitHub's are, each suite's workflow run standing
 * as the event the copy holds of it. The copy holds no workflow's name, so where one check name of
 * one evaluated event is in two suites (`workflowNamesSplitNone`), the names come from GitHub's
 * workflow runs at the head, and only those are read of GitHub.
 */
async function checksFromCopy(
  head: CiHeadV2,
  repositoryPath: string,
  headSHA: string
): Promise<ChecksVerdict | undefined> {
  if (!head.held || head.complete !== true || head.settled !== true || head.checks === null) {
    return undefined;
  }
  const checkRuns: CheckRun[] = head.checks.map((check) => ({
    app: { id: check.app_id },
    check_suite: check.check_suite_id === null ? null : { id: check.check_suite_id },
    conclusion: check.conclusion,
    id: check.check_run_id,
    name: check.name,
    status: check.status,
    unresolved: check.unresolved,
  }));
  const events = new Map<number, SuiteWorkflow>();
  for (const check of head.checks) {
    if (check.check_suite_id !== null && check.workflow_event !== null) {
      events.set(check.check_suite_id, { event: check.workflow_event });
    }
  }
  const counted = newestCheckRuns(
    checkRuns,
    workflowNamesSplitNone(checkRuns, events)
      ? events
      : await workflowRunsAt(repositoryPath, headSHA)
  );
  if (counted.length === 0 || counted.some(({ unresolved }) => unresolved === true)) {
    return undefined;
  }
  const verdict = verdictOf(counted);
  return verdict === "pending" ? undefined : verdict;
}

/** A commit as Dispatch's copy of the CI evidence keys a head: its whole SHA, in lower case. The
 *  copy's read refuses any other (`400 INVALID_COMMIT`). */
const WHOLE_SHA = /^[0-9a-f]{40}$/u;

/** What Dispatch's copy holds of the head, or `undefined` where it could not be read, which leaves
 *  the checks to GitHub's answer. */
async function copiedHead(repository: string, headSHA: string): Promise<CiHeadV2 | undefined> {
  try {
    return await api.getCiHead(repository, headSHA);
  } catch {
    return undefined;
  }
}

/** The pull request's checks at its head, `headSHA`, as one verdict: Dispatch's copy of the CI
 *  evidence where it decides (`checksFromCopy`), else GitHub's own answer. */
async function readChecks(address: GitHubAddress, headSHA: string): Promise<ChecksVerdict> {
  const repository = `${address.owner}/${address.name}`;
  const repositoryPath = `repos/${repository}`;
  const head = WHOLE_SHA.test(headSHA) ? await copiedHead(repository, headSHA) : undefined;
  const copied =
    head === undefined ? undefined : await checksFromCopy(head, repositoryPath, headSHA);
  return copied ?? checksFromGitHub(repositoryPath, headSHA);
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
  const githubReference = useQuery(githubReferenceQuery(address));
  const headSHA = isPullRequest ? githubReference.data?.head?.sha : undefined;
  const checks = useQuery({
    ...GITHUB,
    queryKey: ["github-link-checks", link.url, headSHA],
    queryFn:
      address === undefined || headSHA === undefined
        ? skipToken
        : () => readChecks(address, headSHA),
    retry: false,
  });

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
  // The reference (title, state) and the checks are separate lookups: a failed checks read shows
  // the checks as unavailable, and never takes the title and state already loaded.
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
