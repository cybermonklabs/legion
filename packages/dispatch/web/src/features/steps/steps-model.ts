import { answeredText, setModelText } from "@legion/contracts/step-answers";

import type { Artifact, IssueSteps, StepRecord } from "../../api/types";

type AnsweredStep = NonNullable<NonNullable<IssueSteps["tasks"]>[number]["planned"]>[number];

export type AnsweredState = AnsweredStep["state"];

export type RunState = Exclude<AnsweredState, "not started">;

export type OtherState = { state: "other"; result: string };

export type ShownState = { state: RunState } | OtherState;

type SentBack = Extract<RunState, "failed" | "stopped">;

export type StepEnd =
  | { state: Exclude<RunState, SentBack> }
  | { state: SentBack; returnedTo: string | null }
  | OtherState;

export interface StepCommits {
  start: string | null;
  end: string | null;
}

export type StepRow = StepEnd & {
  id: string;
  label: string;
  role: string;
  type: string;
  agent: string;
  model: string;
  setModel: string;
  answered: string;
  attempt: number;
  started: string | null;
  ended: string | null;
  commits: StepCommits | null;
  planVersion?: number;
  fixOf: string | null;
};

export type PlannedStep = { step: number; name: string } & (
  | { state: "not started" }
  | { state: null }
  | ShownState
);

export interface StepTaskRows {
  task: string;
  needs: string[] | null;
  planned: PlannedStep[];
  rows: StepRow[];
  runsElsewhere?: boolean;
}

const KIND_LABELS: Readonly<Record<Exclude<StepRecord["kind"], "step">, string>> = {
  merge: "Merge",
  retro: "Retro",
};

function returnPlace(place: number | null): string | null {
  if (place === null) return null;
  return place === 0 ? "the retro" : `step ${place}`;
}

function stepEnd(record: StepRecord): StepEnd {
  switch (record.result) {
    case "":
      return { state: "running" };
    case "passed":
      return { state: "passed" };
    case "failed":
    case "stopped":
      return { returnedTo: returnPlace(record.returned_to), state: record.result };
    default:
      return { result: record.result satisfies never, state: "other" };
  }
}

function stepRow(record: StepRecord): StepRow {
  const start = record.start_commit || null;
  const end = record.end_commit || null;
  return {
    ...stepEnd(record),
    agent: record.agent,
    answered: answeredText(record),
    attempt: record.attempt,
    commits: start === null && end === null ? null : { end, start },
    ended: record.ended_at,
    fixOf: record.fix_check || null,
    id: record.id,
    label: record.kind === "step" ? String(record.step) : (KIND_LABELS[record.kind] ?? record.kind),
    model: record.model,
    role: record.role,
    setModel: setModelText(record) ?? "",
    started: record.started_at,
    type: record.type,
  };
}

function plannedStep(answered: AnsweredStep): PlannedStep {
  const { name, step } = answered;
  switch (answered.state) {
    case "not started":
    case "running":
    case "passed":
    case "failed":
    case "stopped":
      return { name, state: answered.state, step };
    default:
      return { name, result: answered.state satisfies never, state: "other", step };
  }
}

export function stepTasks(steps: IssueSteps): StepTaskRows[] {
  return (steps.tasks ?? []).map((task) => ({
    needs: task.needs ?? null,
    planned: (task.planned ?? []).map(plannedStep),
    rows: (task.steps ?? []).map(stepRow),
    task: task.task,
  }));
}

/** A run joins its task by document. A documented run also proves its generation has a
 * registered plan. This bounds the current plan's generation from below, since a later
 * plan can have no runs. Each generation has one plan node and its versions share a
 * document. When a run could belong to the current generation, its binding controls
 * whether the latest state of its step and role can be shown on the card. */
export function planRuns(
  steps: IssueSteps | undefined,
  artifact: Artifact | undefined,
  cards: ReadonlySet<string>
) {
  const tasks = steps?.tasks ?? [];
  let documentedRun: StepRecord | undefined;
  for (const task of tasks) {
    for (const run of task.steps ?? []) {
      if (
        run.plan_document &&
        (documentedRun === undefined || run.generation > documentedRun.generation)
      ) {
        documentedRun = run;
      }
    }
  }
  const documentedGeneration = documentedRun?.generation ?? 0;
  const documentedArtifact = documentedRun?.plan_document?.artifact_id;
  const current = new Map<string, StepTaskRows>();
  const other: StepTaskRows[] = [];
  for (const task of tasks) {
    const hasCard = artifact !== undefined && cards.has(task.task);
    const planned = hasCard && (!task.document || task.document.artifact_id === artifact.id);
    const version = planned ? task.document?.version : undefined;
    const firstPossibleGeneration =
      task.document?.artifact_id === documentedArtifact
        ? documentedGeneration
        : documentedGeneration + 1;
    const group = (includePlan: boolean): StepTaskRows => ({
      needs: includePlan ? (task.needs ?? null) : null,
      planned: includePlan ? (task.planned ?? []).map(plannedStep) : [],
      rows: [],
      task: task.task,
    });
    const joined = group(planned);
    const separate = group(!planned);
    const unboundRoles = new Set<string>();
    for (const record of task.steps ?? []) {
      const document = record.plan_document;
      const matches = hasCard && record.task === task.task && document?.artifact_id === artifact.id;
      const row = stepRow(record);
      if (document && (!matches || document.version !== version)) {
        row.planVersion = document.version;
      }
      (matches ? joined : separate).rows.push(row);
      if (
        record.kind === "step" &&
        record.task === task.task &&
        record.generation >= firstPossibleGeneration
      ) {
        const role = `${record.step}:${record.role}`;
        if (matches) unboundRoles.delete(role);
        else if (!document) unboundRoles.add(role);
      }
    }
    joined.planned = joined.planned.map((step) => {
      if (step.state === "not started") return step;
      const role = step.name.split(":", 1)[0];
      return task.document && !unboundRoles.has(`${step.step}:${role}`)
        ? step
        : { name: step.name, state: null, step: step.step };
    });
    if (hasCard) {
      if (separate.rows.length > 0) joined.runsElsewhere = true;
      current.set(task.task, joined);
    }
    if (separate.rows.length > 0 || (!planned && (separate.planned.length > 0 || !hasCard))) {
      other.push(separate);
    }
  }
  return { current, other };
}

export function stepVariant(steps: IssueSteps): string | null {
  const records = (steps.tasks ?? []).flatMap((task) => task.steps ?? []);
  const newest = Math.max(...records.map((record) => record.generation));
  const named = records.find(
    (record) => record.generation === newest && record.experiment != null && record.variant != null
  );
  return named === undefined ? null : `Experiment ${named.experiment}: variant ${named.variant}`;
}
