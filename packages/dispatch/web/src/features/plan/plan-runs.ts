import type { Artifact, IssueSteps, StepRecord } from "@legion/contracts";
import { newestTimeFirst } from "../../lib/timestamps";
import { type StepTaskRows, stepTaskRows } from "../steps/steps-model";

type ReadTask = Parameters<typeof stepTaskRows>[0];

export function planRuns(
  steps: IssueSteps | undefined,
  artifact: Artifact | undefined,
  taskIds: ReadonlySet<string>
): {
  bindings: ReadonlyMap<string, string | null>;
  cardRuns: ReadonlyMap<string, StepTaskRows>;
  otherTasks: readonly StepTaskRows[];
} {
  const cardRuns = new Map<string, StepTaskRows>();
  const bindings = new Map<string, string | null>();
  if (steps !== undefined && artifact !== undefined) {
    for (const id of taskIds) bindings.set(id, null);
  }
  const otherTasks: StepTaskRows[] = [];
  const version = artifact?.versions?.at(-1)?.number;
  const conversations = new Set(steps?.conversation_sessions ?? []);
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
    if (registered && task.child_issue !== undefined && task.child_issue !== "") {
      bindings.set(task.task, task.child_issue);
    }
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
  return { bindings, cardRuns, otherTasks };
}

export function newestRun(steps: IssueSteps): StepRecord | undefined {
  let newest: StepRecord | undefined;
  for (const task of steps.tasks ?? []) {
    for (const run of task.steps ?? []) {
      if (
        newest === undefined ||
        run.generation > newest.generation ||
        (run.generation === newest.generation &&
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
