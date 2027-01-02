import type { CheckBasis, CheckBlock, CheckResult, ResultCommitStands } from "@legion/contracts";
import {
  derivedResult,
  mergedPullRequestsWords,
  passFromWords,
  subjectPlace,
  subjectStateWords,
} from "@legion/contracts/check-results-words";
import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { checkHistoryQuery, heldIssueQuery, standingResultsQuery } from "../../api/queries";
import { CopyButton } from "../../components/CopyButton";
import { EmptyState } from "../../components/EmptyState";
import { focusLost, focusOwnStop } from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import { pillClassName, pillShapeClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { successText, textMutedOnCanvas } from "../../theme/classes";
import {
  card,
  dangerText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import {
  NO_GITHUB_READER_REASON,
  NO_PULL_REQUEST_ON_BRANCHES_REASON,
  resultRoleWords,
} from "../issue-page/check-facts";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import type { ItemReference } from "../refs/routes";

const PASS_STANDS_LABELS: Record<CheckBlock["pass_stands"]["answer"], string> = {
  no: "No pass stands",
  unknown: "Dispatch cannot say whether a pass stands",
  yes: "A pass stands",
};

const PASS_STANDS_TEXT: Record<CheckBlock["pass_stands"]["answer"], string> = {
  no: dangerText,
  unknown: textMutedOnSurfaceMuted,
  yes: successText,
};

const REASON_WORDS: Record<
  NonNullable<CheckBlock["compared_nothing"]>,
  (repo: string | undefined) => string
> = {
  no_github_reader: (repo) =>
    repo === undefined
      ? NO_GITHUB_READER_REASON
      : `Dispatch has no GitHub reader configured, so it could not read ${repo}.`,
  no_pull_request_on_branches: () => NO_PULL_REQUEST_ON_BRANCHES_REASON,
  no_pull_request_or_branch: () => "This issue holds no pull request and no branch.",
  not_merged: () => "Dispatch knows of no merge into a default branch.",
  read_failed: (repo) =>
    repo === undefined
      ? "A read Dispatch made did not answer."
      : `A read Dispatch made of ${repo} did not answer.`,
  repository_unreadable: (repo = "the repository") => `Dispatch cannot read ${repo}.`,
};

function isKnownReason(reason: string): reason is keyof typeof REASON_WORDS {
  return Object.hasOwn(REASON_WORDS, reason);
}

function reasonWords(reason: string, repo?: string): string {
  if (isKnownReason(reason)) {
    return REASON_WORDS[reason](repo);
  }
  return repo === undefined ? reason : `${reason} (${repo})`;
}

const LEARNED_AT_WORDS: Record<NonNullable<CheckBasis["learned_at"]>["kind"], string> = {
  read_at: "Dispatch read it",
  updated_at: "GitHub updated it",
};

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

function Screenshot({ reference }: { reference: string }): ReactNode {
  return <ReferenceLink reference={reference} testId="verification-result-screenshot" />;
}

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
  if (stands.reason === undefined) {
    return stands.repo === undefined ? "Not known." : `Not known in ${stands.repo}.`;
  }
  return `Not known. ${reasonWords(stands.reason, stands.repo)}`;
}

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
          {}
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
          {}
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
          {}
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

function ComparedWith({ check }: { check: CheckBlock }): ReactNode {
  const bases = check.compared_with ?? [];
  if (bases.length === 0) {
    return check.compared_nothing === undefined ? "" : reasonWords(check.compared_nothing);
  }
  return bases.map((basis, index) => (
    <span key={`${basis.kind}-${basis.commit ?? basis.branch ?? index}`}>
      {index === 0 ? null : ", "}
      <Basis basis={basis} />
    </span>
  ));
}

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

function Check({
  active,
  check,
  issueKey,
}: {
  active: boolean;
  check: CheckBlock;
  issueKey: string;
}): ReactNode {
  const stands = check.pass_stands.answer;
  const label = PASS_STANDS_LABELS[stands];
  const tone = PASS_STANDS_TEXT[stands];
  const from = passFromWords(check.pass_stands);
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
        {}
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
          {check.run === "" ? undefined : (
            <span className="flex min-w-0 items-center gap-1">
              <span className="min-w-0">{check.run}</span>
              <CopyButton label="Copy the command" value={check.run} what="command" />
            </span>
          )}
        </Fact>
        {check.ci === undefined ? null : (
          <Fact label="CI check" testId="verification-check-ci">
            {check.ci.run}
          </Fact>
        )}
        <Fact label="Negative control" testId="verification-check-negative-control">
          {}
          {check.negative_control}
        </Fact>
        <Fact label="Compared with" testId="verification-check-compared-with">
          <ComparedWith check={check} />
        </Fact>
      </dl>
      <BlockReferences reference={check.ref as ItemReference} />
      <CheckResults active={active} check={check} issueKey={issueKey} />
    </li>
  );
}

function CheckResults({
  active,
  check,
  issueKey,
}: {
  active: boolean;
  check: CheckBlock;
  issueKey: string;
}): ReactNode {
  const kept = check.results ?? [];
  const earlier = Math.max(0, (check.result_count ?? kept.length) - kept.length);
  const [open, setOpen] = useState(false);
  const history = useQuery({
    ...checkHistoryQuery(issueKey, check.block_id),
    enabled: active && open,
  });
  const opened = open
    ? history.data?.checks?.find((row) => row.block_id === check.block_id)
    : undefined;
  const results = opened?.results ?? kept;
  const unproved =
    check.ci === undefined || derivedResult(check.ci, results) !== undefined ? null : (
      <p className={`text-sm ${textMutedOnSurface}`} data-testid="verification-check-ci-unproved">
        {check.ci.detail}
      </p>
    );
  if (results.length === 0) {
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
      {earlier > 0 ? (
        <Button
          aria-expanded={open}
          onClick={() => {
            if (open && history.isError) void history.refetch();
            else setOpen(!open);
          }}
        >
          {open && history.isPending
            ? "Loading earlier results…"
            : open && history.isError
              ? "Retry earlier results"
              : open
                ? "Hide earlier results"
                : `Show ${earlier} earlier ${earlier === 1 ? "result" : "results"}`}
        </Button>
      ) : null}
    </>
  );
}

function Checks({
  active,
  issueKey,
  markEmpty,
}: {
  active: boolean;
  issueKey: string;
  markEmpty: boolean;
}): ReactNode {
  const results = useQuery({
    ...standingResultsQuery(issueKey, true),
    enabled: active,
    staleTime: 0,
  });
  const holder = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const leftRetry = useRef(false);
  const line = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            leftRetry.current = element.contains(document.activeElement);
          },
    []
  );
  const failed = results.isError || (results.isPending && results.errorUpdateCount > 0);
  const owed = useRef(false);
  useLayoutEffect(() => {
    owed.current = active;
  }, [active]);
  useLayoutEffect(() => {
    if (failed || !leftRetry.current) return;
    leftRetry.current = false;
    const landing = list.current?.firstElementChild ?? holder.current;
    if (landing instanceof HTMLElement && focusLost()) focusOwnStop(landing);
  });
  useLayoutEffect(() => {
    if (!owed.current || results.isPending) return;
    owed.current = false;
    const first = list.current?.firstElementChild;
    const hidden = document.activeElement?.closest("[hidden]") ?? null;
    if (first instanceof HTMLElement && (focusLost() || hidden !== null)) focusOwnStop(first);
  });

  if (results.isPending && !failed) {
    return (
      <p className={textMutedOnCanvas} data-testid="verification-loading">
        Loading checks…
      </p>
    );
  }
  const read = results.data;
  const checks = read?.checks ?? [];
  return (
    <div className="space-y-3" ref={holder}>
      {failed ? (
        <div data-testid="verification-error" ref={line}>
          <QueryError
            error={results.error}
            failure={results.errorUpdateCount}
            message={
              read === undefined ? "Could not load the checks." : "Could not refresh the checks."
            }
            onRetry={() => results.refetch()}
            retrying={results.fetchStatus !== "idle"}
          />
        </div>
      ) : null}
      {read === undefined ? null : checks.length === 0 ? (
        <div data-testid="verification-no-checks">
          <EmptyState
            elementTiming={markEmpty ? "issue-panel-empty" : undefined}
            key={markEmpty ? "marked" : "unmarked"}
            label="Verification checks empty state"
            message="This Verification document marks no checks."
          />
        </div>
      ) : (
        <ul aria-label="Checks" className="space-y-3" data-testid="verification-checks" ref={list}>
          {checks.map((check) => (
            <Check active={active} check={check} issueKey={issueKey} key={check.block_id} />
          ))}
        </ul>
      )}
    </div>
  );
}

function ChildChecks({ active, childKey }: { active: boolean; childKey: string }): ReactNode {
  const results = useQuery({ ...standingResultsQuery(childKey, true), enabled: active });
  const checks = results.data?.checks ?? [];
  if (checks.length === 0 && !results.isError) return null;
  return (
    <div className="space-y-3" data-testid="verification-child">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <Link
          className={`dispatch-inline-link text-xs font-medium ${textMutedOnCanvas}`}
          data-testid="verification-child-key"
          to={buildIssuePath({ key: childKey, kind: "verification" })}
        >
          {childKey}
        </Link>
      </div>
      {results.isError ? (
        <QueryError
          error={results.error}
          failure={results.errorUpdateCount}
          message={`Could not load the checks of ${childKey}.`}
          onRetry={() => results.refetch()}
          retrying={results.fetchStatus !== "idle"}
        />
      ) : null}
      {checks.length === 0 ? null : (
        <ul aria-label={`Checks of ${childKey}`} className="space-y-3">
          {checks.map((check) => (
            <Check active={active} check={check} issueKey={childKey} key={check.block_id} />
          ))}
        </ul>
      )}
    </div>
  );
}

function ChildrenChecks({ active, issueKey }: { active: boolean; issueKey: string }): ReactNode {
  const client = useQueryClient();
  const children = useQuery({ ...heldIssueQuery(client, issueKey), enabled: false }).data?.children;
  return (children ?? []).map((child) => (
    <ChildChecks active={active} childKey={child.key} key={child.key} />
  ));
}

export function VerificationTab({
  active = true,
  artifact,
  children,
  documentHasWords,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  if (artifact === undefined) {
    return (
      <div className="space-y-4">
        <div data-testid="verification-empty">
          <EmptyState
            elementTiming="issue-panel-empty"
            label="Verification empty state"
            message={`${issueKey} has no Verification document. Make one with:`}
          >
            <code>{`dispatch artifact --issue ${issueKey} --name verification.md`}</code>
            <ReplacingUploadNote />
          </EmptyState>
        </div>
        <ChildrenChecks active={active} issueKey={issueKey} />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="verification-tab">
      {children}
      <Checks active={active} issueKey={issueKey} markEmpty={documentHasWords === false} />
      <ChildrenChecks active={active} issueKey={issueKey} />
    </section>
  );
}
