import type { IssueSteps } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { isReadRefusal } from "../../api/client";
import { issueCloseQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { StepReadNotice, TaskSection, useStepRecords } from "../steps/StepsTab";
import { type StepTaskRows, stepTasks } from "../steps/steps-model";
import { childState, childWaits } from "./plan-child";

function ChildClose({ active, child }: { active: boolean; child: string }): ReactNode {
  const query = useQuery({ ...issueCloseQuery(child), enabled: active });
  if (query.isError) {
    if (isReadRefusal(query.error)) return null;
    return (
      <QueryError
        error={query.error}
        message={`Couldn't load what the close of ${child} waits on: ${query.error.message}`}
        onRetry={() => query.refetch()}
        retrying={query.isFetching}
      />
    );
  }
  if (query.data === undefined) return null;
  const shown = childState(query.data);
  const waits = childWaits(query.data);
  return (
    <>
      <p
        className={`text-sm font-medium ${textSecondaryOnCanvas}`}
        data-plan-child-state={shown.state}
        data-testid="plan-task-child-state"
      >
        {shown.label}
      </p>
      {waits.length === 0 ? null : (
        <ul
          aria-label={`What the close of ${child} waits on`}
          className={`space-y-1 text-xs ${textMutedOnCanvas}`}
        >
          {waits.map((wait) => (
            <li key={wait}>{wait}</li>
          ))}
        </ul>
      )}
    </>
  );
}

function ChildTasks({ child, steps }: { child: string; steps: IssueSteps }): ReactNode {
  const tasks = stepTasks(steps);
  if (tasks.length === 0) {
    return <p className={`text-xs ${textMutedOnCanvas}`}>No step of {child} has run yet.</p>;
  }
  return tasks.map((task) => <TaskSection key={task.task} standalone task={task} />);
}

export function BoundTaskRuns({
  active,
  child,
  runs,
}: {
  active: boolean;
  child: string;
  runs: StepTaskRows;
}): ReactNode {
  const query = useStepRecords(child, active);
  if (query.isError && isReadRefusal(query.error)) return <TaskSection task={runs} />;
  return (
    <TaskSection task={runs}>
      <section
        aria-label={`Child issue ${child}`}
        className="space-y-2"
        data-plan-child={child}
        data-testid="plan-task-child"
      >
        <ChildClose active={active} child={child} />
        <StepReadNotice issueKey={child} query={query} />
        {query.data === undefined ? null : <ChildTasks child={child} steps={query.data} />}
      </section>
    </TaskSection>
  );
}
