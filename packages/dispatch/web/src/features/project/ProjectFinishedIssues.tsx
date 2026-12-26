import { LEGION_PLAN_RATING_MOST } from "@legion/contracts";
import type {
  FinishedIssue,
  PageOfFinishedIssue,
  PlanRecord,
} from "@legion/contracts/dispatch-api-v2";
import { durationText } from "@legion/contracts/elapsed-text";
import { keepPreviousData, type UseQueryResult, useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { projectPlansQuery } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { StepButton } from "../../components/StepButton";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";

function PlanSelection({ plan }: { plan: PlanRecord }): ReactNode {
  const tasks = (plan.tasks ?? []).map((task) => {
    const work = task.role ?? task.steps?.join(", ");
    return work ? `${task.id} (${work})` : task.id;
  });
  return (
    <li>
      <span className="font-medium">{plan.source === "owner" ? "Owner plan" : "Default plan"}</span>
      {` · run ${plan.generation}`}
      {plan.version === null ? null : ` · version ${plan.version}`}
      {tasks.length === 0 ? null : <div>{tasks.join(", ")}</div>}
    </li>
  );
}

function FinishedIssueRow({ issue }: { issue: FinishedIssue }): ReactNode {
  const plans = issue.plans ?? (issue.plan === null ? [] : [issue.plan]);
  const ratings = issue.ratings ?? [];
  const minutes = issue.duration_seconds === null ? null : issue.duration_seconds / 60;
  return (
    <TableRow>
      <TableCell wrap="words">
        <Link className={linkText} to={buildIssuePath({ key: issue.issue, kind: "issue" })}>
          {issue.issue} {issue.title}
        </Link>
      </TableCell>
      <TableCell wrap="words">
        {plans.length === 0 ? (
          "—"
        ) : (
          <ul className="space-y-1">
            {plans.map((plan, index) => (
              <PlanSelection
                key={`${plan.id}:${plan.version ?? `selection-${index}`}`}
                plan={plan}
              />
            ))}
          </ul>
        )}
      </TableCell>
      <TableCell align="right">{minutes === null ? "n/a" : durationText(minutes)}</TableCell>
      <TableCell align="right">{issue.attempts ?? "—"}</TableCell>
      <TableCell align="right">{issue.failures ?? "—"}</TableCell>
      <TableCell align="right">{issue.fixes}</TableCell>
      <TableCell wrap="words">
        {ratings.length === 0 ? (
          "—"
        ) : (
          <ul className="space-y-1">
            {ratings.map((rating) => (
              <li key={rating.step_id}>
                <strong>
                  {rating.rating}/{LEGION_PLAN_RATING_MOST}
                </strong>{" "}
                {rating.reason}
              </li>
            ))}
          </ul>
        )}
      </TableCell>
    </TableRow>
  );
}

export interface FinishedIssuePages {
  query: UseQueryResult<PageOfFinishedIssue>;
  setOffset: (offset: number) => void;
}

export function useFinishedIssuePages(project: string): FinishedIssuePages {
  const [offset, setOffset] = useState(0);
  const query = useQuery({
    ...projectPlansQuery(project, offset),
    placeholderData: keepPreviousData,
    refetchOnMount: "always",
  });
  return { query, setOffset };
}

export function ProjectFinishedIssues({ query, setOffset }: FinishedIssuePages): ReactNode {
  const page = query.data;
  const issues = page?.items ?? [];
  const nextOffset = page === undefined ? 0 : page.offset + page.limit;
  return (
    <section aria-label="Finished issues" className="flex flex-col gap-1">
      <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>Finished issues</h2>
      {query.isError ? (
        <QueryError
          message="Could not load this project's finished issues."
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {query.isPending ? <LoadingSkeleton label="Loading finished issues" /> : null}
      {page === undefined ? null : (
        <>
          <TableShell holdsControls label="Finished issues" size="compact">
            <TableHead>
              <TableHeadCell>Issue</TableHeadCell>
              <TableHeadCell>Plans</TableHeadCell>
              <TableHeadCell align="right">Duration</TableHeadCell>
              <TableHeadCell align="right">Attempts</TableHeadCell>
              <TableHeadCell align="right">Failures</TableHeadCell>
              <TableHeadCell align="right">Fixes</TableHeadCell>
              <TableHeadCell>Retro ratings</TableHeadCell>
            </TableHead>
            <TableBody>
              {issues.length === 0 ? (
                <TableEmpty colSpan={7}>No finished issues on this page.</TableEmpty>
              ) : (
                issues.map((issue) => <FinishedIssueRow issue={issue} key={issue.issue} />)
              )}
            </TableBody>
          </TableShell>
          {page.total > page.limit || page.offset > 0 ? (
            <div className="flex flex-wrap justify-end gap-2">
              <StepButton
                ariaDisabled={page.offset === 0 || query.isPlaceholderData}
                onClick={() => setOffset(Math.max(0, page.offset - page.limit))}
                size="compact"
              >
                Previous page
              </StepButton>
              <StepButton
                ariaDisabled={nextOffset >= page.total || query.isPlaceholderData}
                onClick={() => setOffset(nextOffset)}
                size="compact"
              >
                Next page
              </StepButton>
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}
