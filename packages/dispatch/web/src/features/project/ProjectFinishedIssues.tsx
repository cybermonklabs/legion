import type {
  FinishedIssue,
  PageOfFinishedIssue,
  PlanRecord,
} from "@legion/contracts/dispatch-api-v2";
import { durationText } from "@legion/contracts/elapsed-text";
import { LEGION_PLAN_RATING_MOST } from "@legion/contracts/legion-roles";
import type { ReactNode, RefObject } from "react";
import { Link } from "react-router-dom";

import type { PageRead } from "../../api/page-error";
import { PageError } from "../../components/PageError";
import { ReadStepButton } from "../../components/ReadStepButton";
import { readOut } from "../../components/read-button";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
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
  heading: RefObject<HTMLHeadingElement | null>;
  page: PageOfFinishedIssue | undefined;
  read: PageRead;
  setOffset: (offset: number) => void;
  step: "next" | "previous" | undefined;
}

export function ProjectFinishedIssues({
  heading,
  page,
  read,
  setOffset,
  step,
}: FinishedIssuePage): ReactNode {
  const errorLeft = useFocusHandOff(() => heading.current);
  if (page === undefined) {
    return (
      <div ref={errorLeft}>
        <PageError message="Could not load this project's finished issues." reads={[read]} />
      </div>
    );
  }
  const issues = page.items ?? [];
  const nextOffset = page.offset + page.limit;
  const busy = step !== undefined && readOut(read);
  return (
    <div className="flex flex-col gap-1">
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
          <ReadStepButton
            busy={busy}
            onPress={() => setOffset(Math.max(0, page.offset - page.limit))}
            read={step === "previous" ? read : undefined}
            refused={page.offset === 0 ? "This is the first page." : undefined}
            words={{ busy: "Loading previous page…", idle: "Previous page" }}
          />
          <ReadStepButton
            busy={busy}
            onPress={() => setOffset(nextOffset)}
            read={step === "next" ? read : undefined}
            refused={nextOffset >= page.total ? "This is the last page." : undefined}
            words={{ busy: "Loading next page…", idle: "Next page" }}
          />
        </div>
      ) : null}
    </div>
  );
}
