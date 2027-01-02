import type { IssueSteps, StepRecord } from "@legion/contracts";
import { answeredText, setModelText } from "@legion/contracts/step-answers";

type ReadTask = NonNullable<IssueSteps["tasks"]>[number];
type AnsweredStep = NonNullable<ReadTask["planned"]>[number];

export type AnsweredState = AnsweredStep["state"];

export type RunState = Exclude<AnsweredState, "not started">;

export type OtherState = { state: "other"; result: string };

export type ShownState = { state: RunState | "starting" } | OtherState;

type SentBack = Extract<RunState, "failed" | "stopped">;

export type StepEnd =
  | { state: Exclude<RunState, SentBack> | "starting" }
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
  session: string;
  conversationAvailable: boolean;
  model: string;
  setModel: string;
  answered: string;
  attempt: number;
  started: string | null;
  ended: string | null;
  commits: StepCommits | null;
  fixOf: string | null;
};

type PlannedState = { state: "not started" } | { state: RunState } | OtherState;

export type PlannedStep = { step: number; name: string } & PlannedState;

export interface StepTaskRows {
  task: string;
  needs: string[] | null;
  planned: PlannedStep[];
  rows: StepRow[];
  planVersions?: ReadonlyMap<string, string>;
  runsInHistory?: boolean;
}

export const PLAN_TASK = "@plan";

export const PLAN_TASK_NAME = "The plan";

export function taskTitle(task: string): string {
  return task === PLAN_TASK ? PLAN_TASK_NAME : `Task ${task}`;
}

export function taskWords(task: string): string {
  return task === PLAN_TASK ? "the plan" : `task ${task}`;
}

const KIND_LABELS: Readonly<Record<Exclude<StepRecord["kind"], "step">, string>> = {
  merge: "Merge",
  retro: "Retro",
};

function returnPlace(place: number | null): string | null {
  if (place === null) return null;
  return place === 0 ? "the retro" : `step ${place}`;
}

function namesNoAgent({ agent, model, session, start_commit }: StepRecord): boolean {
  return !(session || agent || model || start_commit);
}

function stepEnd(record: StepRecord): StepEnd {
  const returnedTo = returnPlace(record.returned_to);
  switch (record.result) {
    case "":
      if (record.ended_at !== null) return { returnedTo, state: "stopped" };
      return { state: namesNoAgent(record) ? "starting" : "running" };
    case "passed":
      return { state: "passed" };
    case "failed":
    case "stopped":
      return { returnedTo, state: record.result };
    default:
      return { result: record.result satisfies never, state: "other" };
  }
}

function stepRow(record: StepRecord, conversations: ReadonlySet<string>): StepRow {
  const shown = stepEnd(record);
  const start = record.start_commit || null;
  const end = record.end_commit || null;
  return {
    ...shown,
    agent: record.agent,
    answered: shown.state === "starting" ? "" : answeredText(record),
    attempt: record.attempt,
    commits: start === null && end === null ? null : { end, start },
    conversationAvailable: conversations.has(record.session),
    ended: record.ended_at,
    fixOf: record.fix_check || null,
    id: record.id,
    label: record.kind === "step" ? String(record.step) : (KIND_LABELS[record.kind] ?? record.kind),
    model: record.model,
    role: record.role,
    session: record.session,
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

export function stepTaskRows(task: ReadTask, conversations: ReadonlySet<string>): StepTaskRows {
  return {
    needs: task.needs ?? null,
    planned: (task.planned ?? []).map(plannedStep),
    rows: (task.steps ?? []).map((record) => stepRow(record, conversations)),
    task: task.task,
  };
}

export function stepTasks(steps: IssueSteps): StepTaskRows[] {
  const conversations = new Set(steps.conversation_sessions ?? []);
  return (steps.tasks ?? []).map((task) => stepTaskRows(task, conversations));
}

export function stepVariant(steps: IssueSteps): string | null {
  const records = (steps.tasks ?? []).flatMap((task) => task.steps ?? []);
  const newest = Math.max(...records.map((record) => record.generation));
  const named = records.find(
    (record) => record.generation === newest && record.experiment != null && record.variant != null
  );
  return named === undefined ? null : `Experiment ${named.experiment}: variant ${named.variant}`;
}
