import type { ReactNode } from "react";

import { PlanRunsStatus } from "../plan/PlanItemDetails";
import { TaskRuns, useRecordedStepRuns } from "./StepRuns";
import { stepTasks, stepVariant } from "./steps-model";

export function ObservedStepRuns({
  active,
  issueKey,
}: {
  active: boolean;
  issueKey: string;
}): ReactNode {
  const read = useRecordedStepRuns(issueKey, active);
  return (
    <>
      <PlanRunsStatus steps={read} variant={read.data ? stepVariant(read.data) : null} />
      {read.data && stepTasks(read.data).map((task) => <TaskRuns key={task.task} {...task} />)}
    </>
  );
}
