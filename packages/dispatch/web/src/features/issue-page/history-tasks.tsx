import type { HandoffSummary, IssueSteps } from "@legion/contracts";
import type { UseQueryResult } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useMemo } from "react";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { standsFailed } from "../refs/reference-target";
import { ClaimPlanOutline, noRunLine, plannedStepsName, taskNeedsLine } from "../steps/StepsTab";
import {
  claimTasksOf,
  type PlannedStep,
  type StepTaskRows,
  stepTaskRows,
  stepVariant,
} from "../steps/steps-model";
import { DetailsErrorLine, retryRead } from "./details-error";
import { StateWords } from "./history-entries";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

export function HistoryTasks({
  handoffId,
  handoffs,
  heading,
  runs,
}: {
  handoffId: string | undefined;
  handoffs: UseQueryResult<readonly HandoffSummary[]>;
  heading: RefObject<HTMLElement | null>;
  runs: UseQueryResult<IssueSteps>;
}): ReactNode {
  const runsRetry = useRetryHandOff(() => heading.current);
  const handoffsRetry = useRetryHandOff(() => heading.current);
  const variant = runs.data === undefined ? null : stepVariant(runs.data);
  const { claimTasks, groups } = useMemo(() => {
    const groups: StepTaskRows[] = [];
    const conversations = new Set(runs.data?.conversation_sessions ?? []);
    const claimTasks = claimTasksOf(runs.data).map((task) => stepTaskRows(task, conversations));
    for (const read of runs.data?.tasks ?? []) {
      if (read.claim_plan != null) continue;
      const task = stepTaskRows(read, conversations);
      if (task.rows.length === 0 || task.planned.length > 0 || taskNeedsLine(task) !== null) {
        groups.push(task);
      }
    }
    return { claimTasks, groups };
  }, [runs.data]);
  const handoffMissing =
    handoffId !== undefined &&
    handoffs.data !== undefined &&
    !handoffs.data.some((handoff) => handoff.id === handoffId);
  return (
    <>
      {standsFailed(runs) ? (
        <DetailsErrorLine
          error={runs.error}
          failure={runs.errorUpdateCount}
          message={ANSWER_LINES.steps_unreadable}
          onRetry={retryRead(runs)}
          {...runsRetry}
          retrying={runs.isFetching}
        />
      ) : null}
      {standsFailed(handoffs) ? (
        <DetailsErrorLine
          error={handoffs.error}
          failure={handoffs.errorUpdateCount}
          message={ANSWER_LINES.handoffs_unreadable}
          onRetry={retryRead(handoffs)}
          {...handoffsRetry}
          retrying={handoffs.isFetching}
        />
      ) : null}
      {handoffMissing ? (
        <p
          className={`text-xs ${pageMutedText}`}
          data-handoff-missing=""
          role="status"
          {...pageChrome}
        >
          {ANSWER_LINES.handoff_missing}
        </p>
      ) : null}
      {variant === null ? null : (
        <p
          className={`min-w-0 text-xs break-words ${pageMutedText}`}
          data-step-variant=""
          {...authorText}
        >
          {variant}
        </p>
      )}
      <ClaimPlanOutline tasks={claimTasks} />
      {groups.map((task) => (
        <TaskGroup key={task.task} task={task} />
      ))}
    </>
  );
}

function TaskGroup({ task }: { task: StepTaskRows }): ReactNode {
  const needs = taskNeedsLine(task);
  return (
    <section
      aria-label={`${CONTROL_LABELS.steps_task} ${task.task}`}
      className="flex min-w-0 flex-col gap-2"
      data-step-task={task.task}
    >
      <h3 className={`text-xs font-semibold ${pageMutedText}`} {...pageChrome}>
        {CONTROL_LABELS.steps_task} <span {...authorText}>{task.task}</span>
      </h3>
      {needs === null ? null : (
        <p
          className={`min-w-0 text-xs break-words ${pageMutedText}`}
          data-step-needs=""
          {...authorText}
        >
          {needs}
        </p>
      )}
      <PlannedSteps planned={task.planned} task={task.task} />
      {task.rows.length === 0 ? (
        <p
          className={`min-w-0 text-xs break-words ${pageQuietText}`}
          data-step-no-run=""
          {...authorText}
        >
          {noRunLine(task.task)}
        </p>
      ) : null}
    </section>
  );
}

function PlannedState({ step }: { step: PlannedStep }): ReactNode {
  if (step.state === "not started") {
    return (
      <span className={pageQuietText} {...pageChrome}>
        {CONTROL_LABELS.step_not_started}
      </span>
    );
  }
  return <StateWords shown={step} />;
}

function PlannedSteps({
  planned,
  task,
}: {
  planned: readonly PlannedStep[];
  task: string;
}): ReactNode {
  if (planned.length === 0) return null;
  return (
    <ol
      aria-label={plannedStepsName(task)}
      className="flex min-w-0 flex-wrap gap-2 text-xs"
      data-step-planned=""
    >
      {planned.map((step) => (
        <li
          className={`min-w-0 rounded-md border px-2 py-1 break-words ${pageLineBorder}`}
          key={step.step}
        >
          <span className={`tabular-nums ${pageQuietText}`} {...authorText}>
            {step.step}
          </span>{" "}
          <span className={`font-medium ${pageInkText}`} {...authorText}>
            {step.name}
          </span>{" "}
          <PlannedState step={step} />
        </li>
      ))}
    </ol>
  );
}
