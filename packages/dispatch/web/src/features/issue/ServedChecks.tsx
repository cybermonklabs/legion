import type { CheckBlock } from "@legion/contracts";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ComponentType, ReactNode } from "react";
import { Link } from "react-router-dom";

import { heldIssueQuery, issueCoverageQuery, standingResultsQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { renderPlainHeadline, usePlainHeadline } from "../refs/plain-text";
import { blockTextScope } from "../refs/task-comments";
import {
  Check,
  type RunProps,
  type ScreenshotProps,
  type WhenProps,
} from "../verification/VerificationTab";
import { useDocumentSettled } from "./below-document";
import { issuesNamedBelow, placeChecks, type ServedStatement } from "./served-checks";

interface CheckParts {
  readonly Run: ComponentType<RunProps>;
  readonly Screenshot: ComponentType<ScreenshotProps>;
  readonly When: ComponentType<WhenProps>;
  readonly active: boolean;
}

interface ChecksRead {
  readonly error: unknown;
  readonly errorUpdateCount: number;
  readonly fetchStatus: string;
  readonly refetch: () => unknown;
}

function CheckList({
  Run,
  Screenshot,
  When,
  active,
  checks,
  issue,
  label,
}: CheckParts & { checks: readonly CheckBlock[]; issue: string; label: string }): ReactNode {
  return (
    <ul aria-label={label} className="space-y-3">
      {checks.map((check) => (
        <Check
          Run={Run}
          Screenshot={Screenshot}
          When={When}
          active={active}
          check={check}
          issueKey={issue}
          key={check.ref}
        />
      ))}
    </ul>
  );
}

function IssueChecks({
  checks,
  failed,
  issue,
  ...parts
}: CheckParts & {
  checks: readonly CheckBlock[];
  failed?: ChecksRead;
  issue: string;
}): ReactNode {
  if (checks.length === 0 && failed === undefined) return null;
  return (
    <div className="space-y-3" data-testid="verification-child">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <Link
          className={`dispatch-inline-link text-xs font-medium ${textMutedOnCanvas}`}
          data-testid="verification-child-key"
          to={buildIssuePath({ key: issue, kind: "verification" })}
        >
          {issue}
        </Link>
      </div>
      {failed === undefined ? null : (
        <QueryError
          error={failed.error}
          failure={failed.errorUpdateCount}
          message={`Could not load the checks of ${issue}.`}
          onRetry={() => failed.refetch()}
          retrying={failed.fetchStatus !== "idle"}
        />
      )}
      {checks.length === 0 ? null : (
        <CheckList {...parts} checks={checks} issue={issue} label={`Checks of ${issue}`} />
      )}
    </div>
  );
}

function StatementWords({
  issueKey,
  statement,
}: {
  issueKey: string;
  statement: ServedStatement;
}): ReactNode {
  const { reads, text } = usePlainHeadline(statement.text_tree, statement.text, {
    firstLine: true,
    taskComments: blockTextScope(statement.text_tree),
  });
  const line = text?.text ?? statement.text.trim().split("\n", 1)[0] ?? "";
  return (
    <>
      {reads}
      <Link
        className="dispatch-inline-link min-w-0 font-medium [overflow-wrap:anywhere]"
        data-testid="verification-statement-words"
        to={`${buildIssuePath({ key: issueKey, kind: "spec" })}${blockFragment(statement.block_id)}`}
      >
        {line === "" ? statement.block_id : renderPlainHeadline(line, text)}
      </Link>
    </>
  );
}

export default function ServedChecks({
  issueKey,
  ...parts
}: CheckParts & { issueKey: string }): ReactNode {
  const { active } = parts;
  const settled = useDocumentSettled();
  const client = useQueryClient();
  const statements: readonly ServedStatement[] =
    useQuery({ ...issueCoverageQuery(issueKey), enabled: active }).data?.requirements ?? [];
  const own = useQuery({ ...standingResultsQuery(issueKey, true), enabled: active }).data?.checks;
  const children = (
    useQuery({ ...heldIssueQuery(client, issueKey), enabled: false }).data?.children ?? []
  ).map((child) => child.key);
  const childReads = useQueries({
    queries: children.map((key) => ({ ...standingResultsQuery(key, true), enabled: active })),
  });
  const named = issuesNamedBelow(statements, new Set([issueKey, ...children]));
  const namedReads = useQueries({
    queries: named.map((key) => ({ ...standingResultsQuery(key, true), enabled: active })),
  });
  if (!settled) return null;
  const childChecks = children.map((issue, index) => ({
    checks: childReads[index]?.data?.checks ?? [],
    issue,
  }));
  const standing = new Map([
    ...childChecks.map(({ issue, checks }) => [issue, checks] as const),
    ...named.map((issue, index) => [issue, namedReads[index]?.data?.checks ?? []] as const),
  ]);
  const here = new Set(statements.map((statement) => statement.ref));
  return (
    <>
      {placeChecks(statements, own ?? [], childChecks, standing).map(
        ({ below, count, own: mine, statement }) => (
          <section
            aria-label={statement.text}
            className="space-y-3"
            data-testid="verification-statement"
            key={statement.ref}
          >
            <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
              <StatementWords issueKey={issueKey} statement={statement} />
              <span
                className={`text-xs ${textMutedOnCanvas}`}
                data-testid="verification-statement-count"
              >
                {`${count} ${count === 1 ? "check" : "checks"}`}
              </span>
            </div>
            {mine.length === 0 ? null : (
              <CheckList
                {...parts}
                checks={mine}
                issue={issueKey}
                label={`Checks of ${statement.block_id}`}
              />
            )}
            {below.map(({ checks, issue }) => (
              <IssueChecks {...parts} checks={checks} issue={issue} key={issue} />
            ))}
          </section>
        )
      )}
      {childChecks.map(({ checks, issue }, index) => {
        const read = childReads[index];
        return (
          <IssueChecks
            {...parts}
            checks={checks.filter((check) => !check.serves?.some((ref) => here.has(ref)))}
            failed={read?.isError ? read : undefined}
            issue={issue}
            key={issue}
          />
        );
      })}
    </>
  );
}
