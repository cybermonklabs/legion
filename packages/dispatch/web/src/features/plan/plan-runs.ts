import type { Artifact, IssueSteps, StepRecord } from "@legion/contracts";
import { newestTimeFirst } from "../../lib/timestamps";
import { claimTasksOf, type StepTaskRows, stepTaskRows } from "../steps/steps-model";

type ReadTask = Parameters<typeof stepTaskRows>[0];

export function planRuns(
  steps: IssueSteps | undefined,
  artifact: Artifact | undefined,
  taskIds: ReadonlySet<string>
): {
  cardRuns: ReadonlyMap<string, StepTaskRows>;
  claimTasks: readonly StepTaskRows[];
  otherTasks: readonly StepTaskRows[];
} {
  const cardRuns = new Map<string, StepTaskRows>();
  const otherTasks: StepTaskRows[] = [];
  const version = artifact?.versions?.at(-1)?.number;
  const conversations = new Set(steps?.conversation_sessions ?? []);
  const claimTasks = claimTasksOf(steps).map((task) => stepTaskRows(task, conversations));
  const withVersions = (task: ReadTask): StepTaskRows => {
    const planVersions = new Map<string, string>();
    for (const run of task.steps ?? []) {
      const document = run.plan_document;
      if (document == null) continue;
      const otherPlan = document.artifact_id !== artifact?.id;
      if (otherPlan || document.version !== version) {
        planVersions.set(run.id, `${otherPlan ? "Other plan" : "Plan"} v${document.version}`);
      }
    }
    return { ...stepTaskRows(task, conversations), planVersions };
  };

  for (const task of steps?.tasks ?? []) {
    if (task.claim_plan != null) continue;
    if (artifact === undefined || !taskIds.has(task.task)) {
      otherTasks.push(withVersions(task));
      continue;
    }
    const attached: StepRecord[] = [];
    const other: StepRecord[] = [];
    for (const run of task.steps ?? []) {
      (run.plan_document?.artifact_id === artifact.id ? attached : other).push(run);
    }

    const registered = task.document?.artifact_id === artifact.id;
    cardRuns.set(task.task, {
      ...withVersions({
        ...task,
        needs: registered ? task.needs : null,
        planned: registered ? task.planned : [],
        steps: attached,
      }),
      runsInHistory: other.length > 0,
    });
    if (other.length > 0) {
      otherTasks.push(withVersions({ ...task, needs: null, planned: [], steps: other }));
    }
  }
  return { cardRuns, claimTasks, otherTasks };
}

export function newestRun(steps: IssueSteps): StepRecord | undefined {
  let newest: StepRecord | undefined;
  for (const task of steps.tasks ?? []) {
    for (const run of task.steps ?? []) {
      const generation = run.generation ?? 0;
      const held = newest?.generation ?? 0;
      if (
        newest === undefined ||
        generation > held ||
        (generation === held &&
          newestTimeFirst(
            run.started_at ?? run.ended_at ?? "",
            newest.started_at ?? newest.ended_at ?? ""
          ) < 0)
      ) {
        newest = run;
      }
    }
  }
  return newest;
}
