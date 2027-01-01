import type {
  FinishedIssue,
  PageOfFinishedIssue,
  PlanRecord,
} from "@legion/contracts/dispatch-api-v2";
import { durationText } from "@legion/contracts/elapsed-text";
import { LEGION_PLAN_RATING_MOST } from "@legion/contracts/legion-roles";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { ApiError } from "../../api/client";
import { projectPlansQuery } from "../../api/queries";
import {
  focusLost,
  focusOnHeldControlLanding,
  focusOnMount,
  pressOfWrite,
  type WritePress,
} from "../../components/focus-place";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { type ReadAgainFocus, useReadAgainFocus } from "../../components/read-again-focus";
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
import { linkText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";

function PlanSelection({ plan }: { plan: PlanRecord }): ReactNode {
  const tasks = (plan.tasks ?? []).map((task) => {
    const steps = task.steps?.join(", ");
    return steps ? `${task.id} (${steps})` : task.id;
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

export interface FinishedIssuePage {
  failed?:
    | { readonly error: unknown; readonly retry: () => void; readonly retrying: boolean }
    | undefined;
  focus: ReadAgainFocus;
  page: PageOfFinishedIssue | undefined;
  setOffset: (offset: number) => void;
}

interface FinishedRequest {
  readonly id: string;
  readonly offset: number;
  readonly opened: boolean;
  readonly project: string | undefined;
}

export function useFinishedIssues(
  project: string | undefined,
  heading: RefObject<HTMLElement | null>
): {
  readonly denied: boolean;
  readonly opening: boolean;
  readonly pages: FinishedIssuePage | undefined;
} {
  const [request, setRequest] = useState<FinishedRequest>(() => ({
    id: crypto.randomUUID(),
    offset: 0,
    opened: false,
    project,
  }));
  if (request.project !== project) {
    setRequest({
      id: crypto.randomUUID(),
      offset: 0,
      opened: request.project === undefined,
      project,
    });
  }
  const pageChange = useRef<{ press: WritePress } | null>(null);
  const options = projectPlansQuery(project ?? "", request.offset);
  const query = useQuery({
    ...options,
    enabled: project !== undefined,
    gcTime: 0,
    queryKey: [...options.queryKey, request.id],
  });
  const focus = useReadAgainFocus({ holder: heading, readingAgain: query.isFetched });
  useEffect(() => {
    const change = pageChange.current;
    const title = heading.current;
    if (!query.isFetched || change === null || title === null) return;
    pageChange.current = null;
    if (focusLost() || focusOnHeldControlLanding(change.press, title)) focusOnMount(title);
  }, [heading, query.isFetched]);
  if (project === undefined) {
    return { denied: false, opening: false, pages: undefined };
  }
  const denied =
    query.error instanceof ApiError && (query.error.status === 403 || query.error.status === 404);
  return {
    denied,
    opening: !denied && !request.opened && !query.isFetched,
    pages: {
      failed: query.isError
        ? {
            error: query.error,
            retry: () => void query.refetch(),
            retrying: query.isFetching,
          }
        : undefined,
      focus,
      page: query.data,
      setOffset: (offset) => {
        pageChange.current = { press: pressOfWrite() };
        setRequest({ id: crypto.randomUUID(), offset, opened: true, project });
      },
    },
  };
}

export function ProjectFinishedIssues({
  failed,
  focus,
  page,
  setOffset,
}: FinishedIssuePage): ReactNode {
  if (failed !== undefined) {
    return (
      <div {...focus}>
        <QueryError
          error={failed.error}
          message="Could not load this project's finished issues."
          onRetry={failed.retry}
          retrying={failed.retrying}
        />
      </div>
    );
  }
  if (page === undefined) {
    return <LoadingLine>Loading finished issues…</LoadingLine>;
  }
  const issues = page.items ?? [];
  const nextOffset = page.offset + page.limit;
  return (
    <div className="flex flex-col gap-1" {...focus}>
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
            onClick={() => setOffset(Math.max(0, page.offset - page.limit))}
            refused={page.offset === 0 ? "This is the first page." : undefined}
          >
            Previous page
          </StepButton>
          <StepButton
            onClick={() => setOffset(nextOffset)}
            refused={nextOffset >= page.total ? "This is the last page." : undefined}
          >
            Next page
          </StepButton>
        </div>
      ) : null}
    </div>
  );
}
