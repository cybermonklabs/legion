import type { PlannedStep, StepRecord } from "@legion/contracts";
import { answeredText, isActiveRun, setModelText } from "@legion/contracts";
import type { IssueRuns, IssueRunTask } from "@legion/contracts/dispatch-api-v2";
import { jsonEscape } from "../runner-log";
import type { CommandContext, DispatchToolResult } from "./context";
import { oneLineJson } from "./one-line-json";

export function orDash(value: string | null | undefined): string {
  return value === null || value === undefined || value === "" ? "-" : value;
}

const BLANK = /[\p{Mn}\p{Default_Ignorable_Code_Point}\u2800]/gu;

function quotedCheck(check: string): string {
  return oneLineJson(check).replace(BLANK, jsonEscape);
}

function commitsAndFix(record: StepRecord): string[] {
  const words: string[] = [];
  if (record.start_commit || record.end_commit) {
    const start = record.start_commit?.slice(0, 10) || "-";
    words.push("at", `${start}..${record.end_commit?.slice(0, 10) || "-"}`);
  }
  const check = record.fix_check;
  if (check) {
    const quoted = quotedCheck(check);
    words.push("fix of", /\s/u.test(check) || quoted !== `"${check}"` ? quoted : check);
  }
  return words;
}

function profileWords(record: StepRecord): string[] {
  const profile = record.profile ?? "";
  return profile === "" ? [] : ["profile", profile];
}

function pullRequestWords(record: StepRecord): string[] {
  const repo = record.repo ?? "";
  const number = record.pull_request ?? null;
  return repo === "" || number === null ? [] : ["pr", `${repo}#${number}`];
}

function stepLine(record: StepRecord): string {
  return [
    orDash(record.task),
    record.step,
    record.kind,
    orDash(record.role),
    orDash(record.type),
    "attempt",
    record.attempt,
    orDash(record.agent),
    orDash(record.model),
    orDash(record.started_at),
    ...(isActiveRun(record)
      ? ["running", "running"]
      : [orDash(record.ended_at), orDash(record.result)]),
    "set",
    orDash(setModelText(record)),
    "answered",
    answeredText(record),
    ...profileWords(record),
    ...pullRequestWords(record),
    ...commitsAndFix(record),
  ].join(" ");
}

function taskLine(
  task: string,
  needs: readonly string[] | null,
  planned: readonly PlannedStep[]
): string {
  const states = planned.map((step) => `${step.step} ${step.name} ${step.state}`);
  const needed = needs === null ? "-" : `[${needs.join(",")}]`;
  return `task ${task} needs ${needed}: ${states.join(", ")}`;
}

function variantLines(records: readonly StepRecord[]): string[] {
  const newest = Math.max(...records.map((record) => record.generation));
  const named = records.find(
    (record) => record.generation === newest && record.experiment != null && record.variant != null
  );
  return named === undefined ? [] : [`Experiment ${named.experiment}: variant ${named.variant}.`];
}

export interface TaskRuns extends Omit<IssueRunTask, "planned"> {
  readonly planned?: IssueRunTask["planned"];
  readonly steps: readonly StepRecord[];
}

function sortableStart({ started_at }: StepRecord): string {
  return started_at?.replace("Z", "") ?? "";
}

function textOrder(left: string, right: string): number {
  return Number(left > right) - Number(left < right);
}

function runOrder(left: StepRecord, right: StepRecord): number {
  return (
    left.generation - right.generation ||
    textOrder(sortableStart(left), sortableStart(right)) ||
    textOrder(left.id, right.id)
  );
}

function runsByTask({ tasks, runs }: IssueRuns): TaskRuns[] {
  const stepsOf = new Map<string, StepRecord[]>(tasks.map(({ task }) => [task, []]));
  for (const run of [...runs].sort(runOrder)) {
    const steps = stepsOf.get(run.task);
    if (steps === undefined) stepsOf.set(run.task, [run]);
    else steps.push(run);
  }
  const plan = new Map(tasks.map((task) => [task.task, task]));
  return [...stepsOf].map(([task, steps]) => {
    const { document = null, needs = null, planned = [] } = plan.get(task) ?? {};
    return { task, document, needs, ...(planned.length === 0 ? {} : { planned }), steps };
  });
}

export async function stepsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, issue } = context;
  const read = await client.listSteps(issue());
  const tasks = runsByTask(read);
  const records = tasks.flatMap((task) => task.steps);
  const claimTasks = read.claim_tasks ?? [];
  const claim = claimTasks[0]?.claim_plan;
  if (claim != null) {
    const outline = claimTasks.map((task) =>
      taskLine(task.task, task.needs ?? null, task.planned ?? [])
    );
    return {
      text: [
        read.issue,
        `Claim plan v${claim.version}`,
        ...outline,
        ...(records.length === 0
          ? []
          : ["Earlier runs", ...variantLines(records), ...records.map(stepLine)]),
      ].join("\n"),
      details: { issue: read.issue, tasks: [...claimTasks, ...tasks] },
    };
  }
  const lines = tasks.flatMap((task) => {
    const runs = task.steps.map(stepLine);
    const planned = task.planned ?? [];
    if (planned.length === 0) return runs;
    return [taskLine(task.task, task.needs, planned), ...runs];
  });
  return {
    text: [
      `${read.issue}: ${records.length} steps in ${tasks.length} tasks`,
      ...variantLines(records),
      ...lines,
    ].join("\n"),
    details: { issue: read.issue, tasks },
  };
}
