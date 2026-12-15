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
import { Timestamp } from "../refs/Timestamp";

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

/** The checks' verdict and what decided it: GitHub's own answer, or Dispatch's copy of the CI
 *  evidence, which Dispatch stored at `storedAt` (the copy's `revision_at`). */
type ChecksAnswer =
  | { readonly source: "github"; readonly verdict: ChecksVerdict }
  | { readonly source: "copy"; readonly storedAt: string | null; readonly verdict: ChecksVerdict };

/** What the page knows of a head's workflow runs before it reads GitHub's check runs: the
 *  workflow of each suite it knows, and the Apps whose suites it knows to be workflow runs. */
interface KnownWorkflows {
  readonly actionsApps: ReadonlySet<number>;
  readonly bySuite: ReadonlyMap<number, SuiteWorkflow>;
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
 * is its name and App. A suite whose workflow's name `workflowBySuite` does not hold is keyed by
 * its event alone, which keys the checks as their names would only where
 * `workflowNamesSplitNone` holds. A run whose suite `workflowBySuite` does not hold at all, of
 * GitHub Actions (`actionsApps`) or of an App the answer does not name, is its name and suite:
 * with its workflow unknown, nothing says two such suites are one workflow's runs, so no newer
 * run of one replaces a failed run of another.
 */
function newestCheckRuns(
  checkRuns: readonly CheckRun[],
  workflowBySuite: ReadonlyMap<number, SuiteWorkflow>,
  actionsApps: ReadonlySet<number>
): CheckRun[] {
  const newest = new Map<string, CheckRun>();
  for (const checkRun of checkRuns) {
    const suite = checkRun.check_suite?.id;
    const workflow = suite === undefined ? undefined : workflowBySuite.get(suite);
    if (workflow !== undefined && evaluatedEvents[workflow.event] !== true) continue;
    const key = JSON.stringify(
      workflow !== undefined
        ? ["workflow", checkRun.name, workflow.name ?? null, workflow.event]
        : suite !== undefined && (checkRun.app == null || actionsApps.has(checkRun.app.id))
          ? ["suite", checkRun.name, suite]
          : ["app", checkRun.name, checkRun.app?.id ?? null]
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

/** The id of the GitHub App that GitHub Actions runs as on github.com, the same on every
 *  repository (the server's `contracts.GithubActionsAppID`). */
const GITHUB_ACTIONS_APP = 15368;

/** The Apps whose check suites are workflow runs: GitHub Actions' own; each of `known`; and the
 *  App of each of `checkRuns` whose suite `bySuite` holds as a workflow run's, which also names a
 *  GitHub Enterprise Server's Actions App, whose id is another. */
function actionsAppsOf(
  checkRuns: readonly CheckRun[],
  bySuite: ReadonlyMap<number, SuiteWorkflow>,
  known: ReadonlySet<number>
): Set<number> {
  const apps = new Set([GITHUB_ACTIONS_APP, ...known]);
  for (const { app, check_suite } of checkRuns) {
    if (app && check_suite && bySuite.has(check_suite.id)) apps.add(app.id);
  }
  return apps;
}

/**
 * Whether `known` keys each of GitHub's `checkRuns` as a listing of the head's workflow runs
 * would, so the page need not list them: it holds the suite of each run of GitHub Actions
 * (`actionsAppsOf`), and where it lacks a workflow's name, no name splits a check
 * (`workflowNamesSplitNone`). A suite's workflow and event do not change. A run of another App
 * has no workflow run, so it needs none.
 */
function knownKeysEach(checkRuns: readonly CheckRun[], known: KnownWorkflows): boolean {
  const actionsApps = actionsAppsOf(checkRuns, known.bySuite, known.actionsApps);
  const covered = checkRuns.every(
    ({ app, check_suite }) =>
      !check_suite || (app != null && !actionsApps.has(app.id)) || known.bySuite.has(check_suite.id)
  );
  const named = [...known.bySuite.values()].every(({ name }) => name !== undefined);
  return covered && (named || workflowNamesSplitNone(checkRuns, known.bySuite));
}

/** GitHub's own check runs at `headSHA` that count (`newestCheckRuns`), read whole: its check
 *  runs, and its workflow runs where what is `known` of them does not key every check
 *  (`knownKeysEach`). */
async function countedOnGitHub(
  repositoryPath: string,
  headSHA: string,
  known?: KnownWorkflows
): Promise<CheckRun[]> {
  const checkRuns = await readEveryPage<CheckRun>(
    `${repositoryPath}/commits/${headSHA}/check-runs`,
    "check_runs"
  );
  const workflows =
    known !== undefined && knownKeysEach(checkRuns, known)
      ? known.bySuite
      : await workflowRunsAt(repositoryPath, headSHA);
  const actionsApps = actionsAppsOf(checkRuns, workflows, known?.actionsApps ?? new Set<number>());
  return newestCheckRuns(checkRuns, workflows, actionsApps);
}

/**
 * Only a complete, settled revision can decide a verdict, with no check unresolved or running. A
 * stored failure decides alone, since it errs on the safe side. A stored success is drawn only
 * where GitHub's own counted check runs pass too, and GitHub's answer where they do not: a newer
 * run the copy never received would otherwise stay hidden behind it, since nothing brings a lost
 * revision of a held head back. The copy has workflow events but no workflow names. When names
 * could split a check, they are listed once and kept for GitHub's check runs.
 */
async function checksFromCopy(
  head: CiHeadV2,
  repositoryPath: string,
  headSHA: string
): Promise<ChecksAnswer | undefined> {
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
  const actionsApps = new Set<number>();
  for (const check of head.checks) {
    if (check.check_suite_id !== null && check.workflow_event !== null) {
      events.set(check.check_suite_id, { event: check.workflow_event });
      actionsApps.add(check.app_id);
    }
  }
  const named = workflowNamesSplitNone(checkRuns, events)
    ? undefined
    : await workflowRunsAt(repositoryPath, headSHA);
  const known: KnownWorkflows = { actionsApps, bySuite: named ?? events };
  const counted = newestCheckRuns(
    checkRuns,
    known.bySuite,
    actionsAppsOf(checkRuns, known.bySuite, actionsApps)
  );
  if (counted.length > 0 && !counted.some(({ unresolved }) => unresolved === true)) {
    const verdict = verdictOf(counted);
    if (verdict === "failure") return { source: "copy", storedAt: head.revision_at, verdict };
    if (verdict === "success") {
      const github = await countedOnGitHub(repositoryPath, headSHA, known);
      return github.length > 0 && verdictOf(github) === "success"
        ? { source: "copy", storedAt: head.revision_at, verdict }
        : { source: "github", verdict: verdictOf(github) };
    }
  }
  const github = await countedOnGitHub(repositoryPath, headSHA, known);
  return { source: "github", verdict: verdictOf(github) };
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

/** The pull request's checks at its head, `headSHA`, as one verdict and what decided it:
 *  Dispatch's copy of the CI evidence where it decides (`checksFromCopy`), else GitHub. */
async function readChecks(address: GitHubAddress, headSHA: string): Promise<ChecksAnswer> {
  const repository = `${address.owner}/${address.name}`;
  const repositoryPath = `repos/${repository}`;
  const head = WHOLE_SHA.test(headSHA) ? await copiedHead(repository, headSHA) : undefined;
  const copied =
    head === undefined ? undefined : await checksFromCopy(head, repositoryPath, headSHA);
  if (copied !== undefined) return copied;
  const github = await countedOnGitHub(repositoryPath, headSHA);
  return { source: "github", verdict: verdictOf(github) };
}

/** What decided a pull request's checks, after their verdict: GitHub, or Dispatch's stored copy of
 *  the CI evidence and how long ago Dispatch stored it, which for a success GitHub's check runs
 *  confirmed (`checksFromCopy`). Inside `NoTooltips` its words are the page's, and the time also
 *  says its instant. */
function ChecksSource({ answer }: { answer: ChecksAnswer }): ReactNode {
  const page = usePageWords();
  const words =
    page === null
      ? { agrees: "GitHub agrees", github: "GitHub", stored: "Dispatch, stored" }
      : {
          agrees: page.CONTROL_LABELS.github_checks_confirmed,
          github: page.CONTROL_LABELS.github_checks_read_now,
          stored: page.CONTROL_LABELS.github_checks_stored,
        };
  if (answer.source === "github") return <span>{` · ${words.github}`}</span>;
  return (
    <span>
      {` · ${words.stored}`}
      {answer.storedAt === null ? null : (
        <>
          {" "}
          <Timestamp at={answer.storedAt} exact />
        </>
      )}
      {answer.verdict === "success" ? `; ${words.agrees}` : null}
    </span>
  );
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
  const checksAnswer = checks.isError ? undefined : checks.data;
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
          (dispatch://INFRA-5200). What decided the checks can be longer than a phone's row, so
          outside `NoTooltips` too this chip narrows and wraps its words rather than keep its
          width. */}
      {isPullRequest && (checks.isError || checks.data !== undefined) ? (
        <span
          className={`${page === null ? "min-w-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"} rounded-full px-2 py-0.5 text-xs ${page === null ? `${badgeLow.bg} ${badgeLow.text}` : pageLabelChip}`}
          {...page?.pageChrome}
        >
          {page === null ? (
            <>checks: {checksAnswer?.verdict ?? "unavailable"}</>
          ) : (
            <>
              {page.CONTROL_LABELS.github_checks}:{" "}
              <span className="max-w-full [overflow-wrap:anywhere]" {...page.authorText}>
                {checksAnswer?.verdict ?? "unavailable"}
              </span>
            </>
          )}
          {checksAnswer === undefined ? null : <ChecksSource answer={checksAnswer} />}
        </span>
      ) : null}
    </a>
  );
}
