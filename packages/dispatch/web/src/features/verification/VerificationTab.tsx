import {
  TEST_REPORT_HISTORY_WORDS,
  TEST_REPORT_MISSING_TESTS_WORDS,
  TEST_REPORT_NO_BINDINGS_WORDS,
  derivedResult,
  mergedPullRequestsWords,
  passFromWords,
  subjectPlace,
  subjectStateWords,
  testReportObservationWords,
  testReportRunWords,
  testReportTestWords,
} from "@legion/contracts/check-results-words";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueResultsQuery } from "../../api/queries";
import type { CheckBasis, CheckBlock, CheckResult, ResultCommitStands } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { pillClassName, pillShapeClassName } from "../../components/Pill";
import { safeExternalHref } from "../../lib/external-href";
import { successText, textMutedOnCanvas } from "../../theme/classes";
import {
  card,
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import {
  NO_PULL_REQUEST_ON_BRANCHES_REASON,
  NOT_YET_DUE_LABEL,
  NOT_YET_DUE_REASON,
  resultRoleWords,
  testReportReasonFact,
} from "../issue-page/check-facts";
import { NodeFacts } from "../issue-page/NodeFacts";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { AgentName } from "../refs/AgentName";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { Timestamp } from "../refs/Timestamp";

/**
 * The one line that answers the gate's question for a check: whether a pass of it stands at
 * what the check compared its results with. The server decides it, and no word here reads a
 * result: a pass and a fail that count at one head of a `before_merge` check leave that head
 * `unknown`, whoever recorded them, and a check compared with a branch takes its newest result
 * that counts.
 */
const PASS_STANDS_LABELS: Record<CheckBlock["pass_stands"]["answer"], string> = {
  no: "No pass stands",
  unknown: "Dispatch cannot say whether a pass stands",
  yes: "A pass stands",
};

/** The pill sits on `surfaceMutedBg`, so its muted answer takes the token written for that
 *  background: `textMutedOnSurface` is slate-500, which is 4.34:1 on slate-100 and under
 *  WCAG AA's 4.5:1 for text this size (axe's `color-contrast`, serious). */
const PASS_STANDS_TEXT: Record<CheckBlock["pass_stands"]["answer"], string> = {
  no: dangerText,
  unknown: textMutedOnSurfaceMuted,
  yes: successText,
};

/** Why a check compared its results with nothing at all, and why one result's commit could not
 *  be placed. The check's set types this map and answers both. Each function takes the repository
 *  the answer is about where the server names one (`repo`). Keyed by `compared_nothing`'s reasons,
 *  so a new comparison reason is a type error until it has words here. A new result reason
 *  appears by its code until it has words. */
const REASON_WORDS: Record<
  NonNullable<CheckBlock["compared_nothing"]>,
  (repo: string | undefined) => string
> = {
  no_pull_request_on_branches: () => NO_PULL_REQUEST_ON_BRANCHES_REASON,
  not_yet_due: () => NOT_YET_DUE_REASON,
  no_pull_request_or_branch: () => "This issue holds no pull request and no branch.",
  not_merged: () => "The work has no merge that Dispatch knows.",
  read_failed: (repo) =>
    repo === undefined
      ? "A read Dispatch made did not answer."
      : `A read Dispatch made of ${repo} did not answer.`,
  repository_unreadable: (repo = "the repository") => `Dispatch cannot read ${repo}.`,
};

/** Whether a reason the server sent is one this build words. The server gives the reasons its
 *  own build knows, so a newer Dispatch can send one this build has no words for. */
function isKnownReason(reason: string): reason is keyof typeof REASON_WORDS {
  return Object.hasOwn(REASON_WORDS, reason);
}

/** `reason` in words, naming `repo` where the server names the repository the answer is about.
 *  A reason this build has no words for shows as the server gave it, with that repository beside
 *  it in parentheses, so the answer still says which repository it is about. */
function reasonWords(reason: string, repo?: string): string {
  if (isKnownReason(reason)) {
    return REASON_WORDS[reason](repo);
  }
  return repo === undefined ? reason : `${reason} (${repo})`;
}

/** Which time a basis learned from a pull request carries: when Dispatch last read the pull
 *  request from GitHub, or the pull request's own update time as GitHub gave it. */
const LEARNED_AT_WORDS: Record<NonNullable<CheckBasis["learned_at"]>["kind"], string> = {
  read_at: "Dispatch read it",
  updated_at: "GitHub updated it",
};

/** One name/value row of a check or a result. A value the writer left blank still shows its
 *  name: that the check named no negative control is itself what a reader came to see. */
function Fact({
  children,
  label,
  testId,
}: {
  children?: ReactNode;
  label: string;
  testId: string;
}): ReactNode {
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-x-2">
      <dt className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd
        className={`min-w-0 text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}
        data-testid={testId}
      >
        {children === undefined || children === "" ? "—" : children}
      </dd>
    </div>
  );
}

/** A screenshot a result names, which is a `dispatch://` reference to an image document of the
 *  issue that recorded it; one that names nothing shows as the text it is. */
function Screenshot({ reference }: { reference: string }): ReactNode {
  return <ReferenceLink reference={reference} testId="verification-result-screenshot" />;
}

/** What one basis is, in words: the commit a reader named in the request, the head of a pull
 *  request (or the final head of a merged pull request when `merged` is set), or a branch. The
 *  commit itself is drawn beside this, whole. A basis in a repository the issue links a pull
 *  request in and does not resolve to names that repository (`repo`), so it reads apart from a
 *  pull request or a branch of the issue's own repository: `owner/repo#7` is GitHub's own name
 *  for that pull request. */
function basisWords(basis: CheckBasis): string {
  if (basis.kind === "branch") {
    const branch = `branch ${basis.branch ?? ""}`;
    return basis.repo === undefined ? branch : `${branch} of ${basis.repo}`;
  }
  if (basis.kind === "pull_request") {
    const head = basis.merged === true ? "the final head of" : "the head of";
    const merged = basis.merged === true ? "merged " : "";
    if (basis.pull_request === undefined) return `${head} the ${merged}pull request`;
    return basis.repo === undefined
      ? `${head} ${merged}pull request ${basis.pull_request}`
      : `${head} ${merged}${basis.repo}#${basis.pull_request}`;
  }
  return "the commit this read named";
}

/** One commit or branch a check's results are compared with: what it is, its whole commit
 *  where it has one, and when Dispatch learned that commit. A reader who sees a comparison
 *  older than the last push reads it here. */
function Basis({ basis }: { basis: CheckBasis }): ReactNode {
  const commit = basis.commit ?? "";
  return (
    <>
      {basisWords(basis)}
      {commit === "" ? null : (
        <>
          {" "}
          <code className="break-all">{commit}</code>
        </>
      )}
      {basis.learned_at === undefined ? null : (
        <span className={textMutedOnSurface}>
          {" ("}
          {LEARNED_AT_WORDS[basis.learned_at.kind]} <Timestamp at={basis.learned_at.at} />)
        </span>
      )}
    </>
  );
}

/** The first fact of each result: where its commit stands against what its check compared
 *  with. At one of those commits, naming which; at another commit; or not known, with the
 *  reason Dispatch could not say. An answer a linked repository decided names it (`repo`). */
function CommitStands({ stands }: { stands: ResultCommitStands | undefined }): ReactNode {
  if (stands === undefined) {
    return undefined;
  }
  if (stands.answer === "at_basis") {
    return stands.basis === undefined ? (
      "At a commit this check compared with"
    ) : (
      <>
        At <Basis basis={stands.basis} />
      </>
    );
  }
  if (stands.answer === "other_commit") {
    return stands.repo === undefined ? "At another commit" : `At another commit of ${stands.repo}`;
  }
  // The reason is the server's to give and may be absent, so an unknown answer stands on its
  // own where there is none.
  if (stands.reason === undefined) {
    return stands.repo === undefined ? "Not known." : `Not known in ${stands.repo}.`;
  }
  return `Not known. ${reasonWords(stands.reason, stands.repo)}`;
}

/** The second fact of each result: whether the check's words moved after the result was
 *  recorded. The two versions are the reader's handles on the wording each one read. */
function checkWordsText(result: CheckResult, checkVersion: number): string | undefined {
  if (result.check_words_moved === undefined) {
    return undefined;
  }
  return result.check_words_moved
    ? `An older wording of this check (version ${result.check_version}, the check is at ${checkVersion})`
    : `This check's words (version ${result.check_version})`;
}

function Result({
  checkVersion,
  result,
}: {
  checkVersion: number;
  result: CheckResult;
}): ReactNode {
  const retracted = result.retracted;
  const notCounted = result.not_counted ?? "";
  return (
    <li className="space-y-2" data-testid="verification-result">
      <div className={`flex flex-wrap items-center gap-x-2 gap-y-1 text-sm ${textMutedOnSurface}`}>
        <span
          className={`${pillShapeClassName} ${surfaceMutedBg} ${result.verdict === "pass" ? successText : dangerText}`}
          data-testid="verification-result-verdict"
        >
          {result.verdict === "pass" ? "Pass" : "Fail"}
        </span>
        {retracted === undefined ? null : (
          <span className={pillClassName("label")} data-testid="verification-result-retracted">
            Retracted
          </span>
        )}
        <span data-testid="verification-result-role">{resultRoleWords(result)}</span>
        <span aria-hidden="true">·</span>
        <Timestamp at={result.created_at} />
      </div>
      <dl className="grid gap-x-6 gap-y-1 sm:grid-cols-2">
        <Fact label="Surface" testId="verification-result-surface">
          {result.surface}
        </Fact>
        <Fact label="Run" testId="verification-result-run">
          {result.run}
        </Fact>
        <Fact label="Observed" testId="verification-result-observed">
          {/* What the run printed, as the characters it is: `check-result-observed`. */}
          {result.observed === "" ? "This result carries no reading." : result.observed}
        </Fact>
        <Fact label="Commit" testId="verification-result-commit">
          {result.commit_sha === "" ? undefined : (
            <code className="break-all">{result.commit_sha}</code>
          )}
        </Fact>
        <Fact label="The commit stands" testId="verification-result-commit-stands">
          <CommitStands stands={result.commit_stands} />
        </Fact>
        <Fact label="Recorded against" testId="verification-result-check-words">
          {checkWordsText(result, checkVersion)}
        </Fact>
        <Fact label="Negative control" testId="verification-result-negative-control">
          {/* As the characters it is: the reading list's `check-result-negative-control`. */}
          {result.negative_control}
        </Fact>
        <Fact label="Failed" testId="verification-result-failed">
          {String(result.failed)}
        </Fact>
        <Fact label="Skipped" testId="verification-result-skipped">
          {String(result.skipped)}
        </Fact>
        <Fact label="Excluded" testId="verification-result-excluded">
          {String(result.excluded)}
        </Fact>
      </dl>
      {retracted === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-testid="verification-result-retraction">
          {/* As the characters it is: the reading list's `check-retraction-reason`. */}
          Retracted: {retracted.reason}{" "}
          <span className={textMutedOnSurface}>
            · <AgentName actor={retracted.actor} inline /> · <Timestamp at={retracted.created_at} />
          </span>
        </p>
      )}
      {(result.screenshots ?? []).length === 0 ? null : (
        <div className={`flex flex-wrap items-center gap-x-2 text-sm ${textMutedOnSurface}`}>
          <span className="text-xs font-medium">Screenshots</span>
          {(result.screenshots ?? []).map((reference) => (
            <Screenshot key={reference} reference={reference} />
          ))}
        </div>
      )}
      {notCounted === "" ? null : (
        <p
          className={`text-sm ${textMutedOnSurface}`}
          data-testid="verification-result-not-counted"
        >
          It counts for nothing: {notCounted}
        </p>
      )}
    </li>
  );
}

/** What the server compared this check's results with, in the order it asked about them, or
 *  the reason it compared them with nothing. */
function ComparedWith({ check }: { check: CheckBlock }): ReactNode {
  const bases = check.compared_with ?? [];
  if (bases.length === 0) {
    // compared_nothing is the server's to give: where it holds none, the fact shows its dash.
    return check.compared_nothing === undefined ? "" : reasonWords(check.compared_nothing);
  }
  return bases.map((basis, index) => (
    <span key={`${basis.kind}-${basis.commit ?? basis.branch ?? index}`}>
      {index === 0 ? null : ", "}
      <Basis basis={basis} />
    </span>
  ));
}

/** One row for each head a pass of the check must stand at, under the pill: the pull request, its
 *  whole head, its state and its roles, in the words `dispatch results` prints on the line of that
 *  head (`subjectPlace`, `subjectStateWords`), so a pull request of another repository than the
 *  issue's names that repository beside its number; then the line that counts the merged pull
 *  requests, which decide nothing while one is open. The pill keeps the answer of the whole
 *  check. */
function Heads({ check }: { check: CheckBlock }): ReactNode {
  const subjects = check.pass_stands.subjects ?? [];
  if (subjects.length === 0) return null;
  const merged = mergedPullRequestsWords(check);
  return (
    <div className="space-y-1">
      <ul aria-label={`Heads of ${check.block_id}`} className="space-y-1">
        {subjects.map((subject) => (
          <li
            className={`text-sm break-words ${textSecondaryOnSurface}`}
            data-pass-stands={subject.answer}
            data-testid="verification-check-head"
            key={`${subject.basis.kind}-${subject.basis.repo ?? ""}-${subject.basis.pull_request ?? subject.basis.branch ?? ""}-${subject.basis.commit ?? ""}`}
          >
            {subjectPlace(subject.basis)} at{" "}
            <code className="break-all">{subject.basis.commit ?? "an unnamed commit"}</code>:{" "}
            {subjectStateWords(subject)}
          </li>
        ))}
      </ul>
      {merged === undefined ? null : (
        <p className={`text-sm ${textMutedOnSurface}`} data-testid="verification-check-merged">
          {merged}
        </p>
      )}
    </div>
  );
}

/** One check of the Verification document. Its head line's groups, in this order: its standing
 *  (whether its pass stands, and from whom, which is the list the head rows and `dispatch
 *  results` name them from: each role, then a session with no role of the issue where the server
 *  says the pass of one stands, `passFromWords`), then its words; when the line is too narrow
 *  the words move under the standing whole and wrap inside themselves. Its facts follow as a list
 *  of names and values, then its results. */
function Check({ check }: { check: CheckBlock }): ReactNode {
  const stands = check.pass_stands.answer;
  const [label, tone] =
    check.pass_stands.reason === "not_yet_due"
      ? [NOT_YET_DUE_LABEL, textMutedOnSurfaceMuted]
      : [PASS_STANDS_LABELS[stands], PASS_STANDS_TEXT[stands]];
  const from = passFromWords(check.pass_stands);
  const results = check.results ?? [];
  const report = check.report;
  const reportRun = report === undefined ? undefined : testReportRunWords(report);
  const reportHref = report?.run_url ? safeExternalHref(report.run_url) : null;
  return (
    <li
      className={`space-y-3 rounded-lg p-3 ${card}`}
      data-pass-stands={stands}
      data-testid="verification-check"
    >
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <span className="inline-flex flex-wrap items-baseline gap-x-2">
          <span
            className={`${pillShapeClassName} ${surfaceMutedBg} ${tone}`}
            data-testid="verification-check-pass-stands"
          >
            {label}
          </span>
          {from === "" ? null : (
            <span
              className={`text-sm ${textMutedOnSurface}`}
              data-testid="verification-check-roles"
            >
              {from}
            </span>
          )}
        </span>
        {/* A check's words are shown as the characters they are, and so are its negative
            control, a result's reading and a retraction's reason below: the reading list's
            `check-text` (`DISPATCH_READING_SURFACES`) says why. */}
        <span className="min-w-0 font-medium [overflow-wrap:anywhere]">{check.text}</span>
      </div>
      <Heads check={check} />
      <dl className="grid gap-x-6 gap-y-1 sm:grid-cols-2">
        <Fact label="When" testId="verification-check-when">
          {check.when}
        </Fact>
        {check.branches?.length ? (
          <Fact label="Branches" testId="verification-check-branches">
            {check.branches.join(", ")}
          </Fact>
        ) : null}
        <Fact label="Surface" testId="verification-check-surface">
          {check.surface}
        </Fact>
        <Fact label="Run" testId="verification-check-run">
          {check.run}
        </Fact>
        {check.ci === undefined ? null : (
          <Fact label="CI check" testId="verification-check-ci">
            {check.ci.run}
          </Fact>
        )}
        {reportRun === undefined ? null : (
          <Fact label="CI test report" testId="verification-check-test-report">
            {reportHref === null ? (
              reportRun
            ) : (
              <a
                className={`underline ${linkText} ${linkHoverText} ${focusVisibleRing}`}
                href={reportHref}
                rel="noreferrer"
                target="_blank"
              >
                {reportRun}
              </a>
            )}
          </Fact>
        )}
        {report?.tests.length ? (
          <Fact label="CI tests" testId="verification-check-report-tests">
            <ul>
              {report.tests.map((test) => (
                <li key={`${test.test_id}:${test.revision}`}>{testReportTestWords(test)}</li>
              ))}
            </ul>
          </Fact>
        ) : null}
        {report?.missing_tests?.length ? (
          <Fact label={TEST_REPORT_MISSING_TESTS_WORDS} testId="verification-check-report-missing">
            <ul>
              {report.missing_tests.map((target) => (
                <li key={target}>{target}</li>
              ))}
            </ul>
          </Fact>
        ) : null}
        <Fact label="Negative control" testId="verification-check-negative-control">
          {/* As the characters it is: the reading list's `check-negative-control`. */}
          {check.negative_control}
        </Fact>
        <Fact label="Compared with" testId="verification-check-compared-with">
          <ComparedWith check={check} />
        </Fact>
      </dl>
      <BlockReferences reference={check.ref} />
      {report?.reason ? <NodeFacts facts={[testReportReasonFact(report.reason)]} /> : null}
      {report?.history?.length ? (
        <details
          className={`text-sm [overflow-wrap:anywhere] ${textMutedOnSurface}`}
          open={stands === "unknown" || report.history.some((entry) => entry.attempt_conflict)}
        >
          <summary className="cursor-pointer font-medium">{TEST_REPORT_HISTORY_WORDS}</summary>
          <ul className="mt-1 space-y-1 pl-4">
            {report.history.map((entry) => (
              <li key={entry.report_id}>
                {testReportObservationWords(entry)}
                {entry.tests.length === 0 ? (
                  <p className="pl-4">{TEST_REPORT_NO_BINDINGS_WORDS}</p>
                ) : (
                  <ul className="pl-4">
                    {entry.tests.map((test) => (
                      <li key={`${test.test_id}:${test.revision}`}>{testReportTestWords(test)}</li>
                    ))}
                  </ul>
                )}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
      <CheckResults check={check} results={results} />
    </li>
  );
}

/** A check's results, newest first. A check CI proves holds each result the server derives from
 *  the CI run it names, one at each head where that run passed or failed, drawn as a recorded one
 *  is. Its `ci` is the read of one head, and the result that read derived is the one `ci.result`
 *  names (`derivedResult`). Where that read derived none, the server's sentence saying why comes
 *  first, above every result the check holds, one derived at another head among them, as
 *  `dispatch results --issue` heads the check with it. A result the server says counts for
 *  nothing ends with the server's reason (`not_counted`). The tab reads that run as of its own
 *  load and asks GitHub nothing more. */
function CheckResults({
  check,
  results,
}: {
  check: CheckBlock;
  results: readonly CheckResult[];
}): ReactNode {
  const unproved =
    check.ci === undefined || derivedResult(check.ci, results) !== undefined ? null : (
      <p className={`text-sm ${textMutedOnSurface}`} data-testid="verification-check-ci-unproved">
        {check.ci.detail}
      </p>
    );
  if (results.length === 0) {
    if (check.report !== undefined) return unproved;
    return (
      unproved ?? (
        <p className={`text-sm ${textMutedOnSurface}`} data-testid="verification-check-no-results">
          No result recorded against this check.
        </p>
      )
    );
  }
  return (
    <>
      {unproved}
      <ul
        aria-label={`Results of ${check.block_id}`}
        className="space-y-3"
        data-testid="verification-check-results"
      >
        {results.map((result) => (
          <Result checkVersion={check.version} key={result.id} result={result} />
        ))}
      </ul>
    </>
  );
}

function Checks({ issueKey, markEmpty }: { issueKey: string; markEmpty: boolean }): ReactNode {
  const results = useQuery(issueResultsQuery(issueKey));

  if (results.isPending) {
    return (
      <p className={textMutedOnCanvas} data-testid="verification-loading">
        Loading checks…
      </p>
    );
  }
  if (results.isError) {
    return (
      <p className={dangerText} data-testid="verification-error">
        Could not load the checks.
      </p>
    );
  }
  if ((results.data.checks ?? []).length === 0) {
    return (
      <div data-testid="verification-no-checks">
        <EmptyState
          // The tab's first screen is the Verification document's first words; a document with
          // none paints this line in their place (`lib/first-load.ts`).
          elementTiming={markEmpty ? "issue-panel-empty" : undefined}
          // Drawn anew once marked: Element Timing reports only a mark present at the paint.
          key={markEmpty ? "marked" : "unmarked"}
          label="Verification checks empty state"
          message="This Verification document marks no checks."
        />
      </div>
    );
  }

  return (
    <ul aria-label="Checks" className="space-y-3" data-testid="verification-checks">
      {(results.data.checks ?? []).map((check) => (
        <Check check={check} key={check.block_id} />
      ))}
    </ul>
  );
}

/**
 * The issue's Verification document and, under it, each `check` block of it with every result
 * recorded against that check, newest first. `children` is the document itself, which the page
 * renders, so this panel owns only what the checks say. An issue with no Verification document
 * shows the command that makes one.
 */
export function VerificationTab({
  artifact,
  children,
  documentHasWords,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  if (artifact === undefined) {
    return (
      <div data-testid="verification-empty">
        <EmptyState
          elementTiming="issue-panel-empty"
          action={
            <>
              <code>{`dispatch artifact --issue ${issueKey} --name verification.md`}</code>
              <ReplacingUploadNote />
            </>
          }
          label="Verification empty state"
          message={`${issueKey} has no Verification document. Make one with:`}
        />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="verification-tab">
      {children}
      <Checks issueKey={issueKey} markEmpty={documentHasWords === false} />
    </section>
  );
}
