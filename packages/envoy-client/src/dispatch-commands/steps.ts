import type { PlannedStep, StepRecord } from "@legion/contracts";
import { answeredText, setModelText } from "@legion/contracts";
import type { ClaimStep, ClaimStepInput, StepTask } from "@legion/contracts/dispatch-api-v2";
import { STEP_TASK_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { messageFor } from "../errors";
import { jsonEscape } from "../runner-log";
import { ToolInputError } from "../tool-input-errors";
import { type OutlineTask, parseClaimOutline } from "./claim-outline";
import {
  type CommandContext,
  type DispatchToolResult,
  type DryRunContext,
  type DryRunVerdict,
  defined,
  optionalString,
  type ToolArguments,
} from "./context";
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
    ...(record.ended_at === null
      ? ["running", "running"]
      : [record.ended_at, orDash(record.result)]),
    "set",
    orDash(setModelText(record)),
    "answered",
    answeredText(record),
    ...profileWords(record),
    ...pullRequestWords(record),
    ...commitsAndFix(record),
  ].join(" ");
}

function claimStepState(step: ClaimStep): string {
  const times = [];
  if (step.started_at !== null) times.push(`started ${step.started_at}`);
  if (step.ended_at !== null) times.push(`ended ${step.ended_at}`);
  return times.length === 0 ? step.state : `${step.state} (${times.join(", ")})`;
}

function taskLine(
  task: string,
  needs: readonly string[] | null,
  planned: readonly (PlannedStep | ClaimStep)[]
): string {
  const states = planned.map(
    (step) =>
      `${step.step} ${step.name} ${"started_at" in step ? claimStepState(step) : step.state}`
  );
  const needed = needs === null ? "-" : `[${needs.join(",")}]`;
  return `task ${task} needs ${needed}: ${states.join(", ")}`;
}

function variantLines(records: readonly StepRecord[]): string[] {
  const newest = Math.max(...records.map((record) => record.generation ?? 0));
  const named = records.find(
    (record) =>
      (record.generation ?? 0) === newest && record.experiment != null && record.variant != null
  );
  return named === undefined ? [] : [`Experiment ${named.experiment}: variant ${named.variant}.`];
}

type StepsRequest =
  | { readonly kind: "read" }
  | { readonly kind: "outline"; readonly tasks: OutlineTask[] }
  | {
      readonly kind: "change";
      readonly task: string;
      readonly action: ClaimStepInput["action"];
      readonly step?: string;
    };

function stepsRequest(args: ToolArguments): StepsRequest {
  const outline = optionalString(args, "outline");
  const action = optionalString(args, "action");
  const task = optionalString(args, "task");
  const step = optionalString(args, "step");
  const refuse = (problems: string[]): never => {
    throw new ToolInputError("dispatch_steps", problems, { aboutAFlag: false });
  };
  if (outline !== undefined) {
    if (action !== undefined || task !== undefined || step !== undefined) {
      return refuse(["save the outline with --file in its own command"]);
    }
    const parsed = parseClaimOutline(outline);
    if (parsed.problems.length !== 0) return refuse(parsed.problems);
    return { kind: "outline", tasks: parsed.tasks };
  }
  if (action === undefined && task === undefined && step === undefined) return { kind: "read" };
  if (action !== "start" && action !== "done" && action !== "drop") {
    return refuse(["choose start, done or drop"]);
  }
  if (task === undefined || !STEP_TASK_PATTERN.test(task)) {
    return refuse(["give the short task ID after the action"]);
  }
  return { kind: "change", task, action, ...defined("step", step) };
}

export async function stepsDryRun({ args }: DryRunContext): Promise<DryRunVerdict> {
  try {
    stepsRequest(args);
    return { kind: "passed" };
  } catch (error) {
    if (error instanceof ToolInputError) return { kind: "refused", refusal: error };
    throw error;
  }
}

export async function stepsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const request = stepsRequest(context.args);
  const { client, actor } = context;
  const issue = context.issue();
  if (request.kind === "change") {
    const receipt = await client.changeClaimStep(issue, request.task, {
      action: request.action,
      actor,
      ...defined("step", request.step),
    });
    const name =
      receipt.step.name === receipt.task ? receipt.task : `${receipt.task} ${receipt.step.name}`;
    const needs = receipt.unfinished_needs;
    return {
      text: `${name} ${claimStepState(receipt.step)}`,
      details: { issue, ...receipt },
      ...(needs.length === 0
        ? {}
        : { warnings: [`dispatch: warning: unfinished dependencies: ${needs.join(", ")}`] }),
    };
  }
  const read = await client.listSteps(issue);
  if (request.kind === "read") return renderSteps(read);

  const plan = read.claim_tasks?.[0]?.claim_plan;
  const previous = plan?.version ?? 0;
  const version = previous + 1;
  await client.saveClaimPlan(read.issue, {
    id: plan?.id ?? crypto.randomUUID(),
    actor,
    previous_version: previous,
    version,
    tasks: request.tasks,
  });
  try {
    return renderSteps(await client.listSteps(read.issue));
  } catch (error) {
    throw new Error(`Saved claim plan v${version}. Could not read it back: ${messageFor(error)}`, {
      cause: error,
    });
  }
}

function renderSteps(read: {
  readonly issue: string;
  readonly tasks: readonly StepTask[];
  readonly claim_tasks?: readonly StepTask[];
}): DispatchToolResult {
  const tasks = read.tasks.map((task) => ({ ...task, steps: task.steps ?? [] }));
  const records = tasks.flatMap((task) => task.steps);
  const claimTasks = read.claim_tasks ?? [];
  const claim = claimTasks[0]?.claim_plan;
  if (claim != null) {
    const outline = claimTasks.map((task) =>
      taskLine(task.task, task.needs ?? null, task.claim_steps ?? task.planned ?? [])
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
    return [taskLine(task.task, task.needs ?? null, planned), ...runs];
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
