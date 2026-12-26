import type { IssuePlanningView, IssueSteps, PlannedStep, StepRecord } from "@legion/contracts";
import {
  answeredText,
  LEGION_PLAN_RATING_MOST,
  planningCustodyLabel,
  setModelText,
} from "@legion/contracts";
import type { VerifiedCloseState } from "@legion/contracts/dispatch-api-v2";
import { httpUrl } from "../envoy-config";
import { jsonEscape } from "../runner-log";
import type { CommandContext, DispatchToolResult } from "./context";
import { attributeValueText, oneLineJson } from "./one-line-json";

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

type TaskWorkflow = NonNullable<IssueSteps["task_workflow"]>;
type TaskAttempt = TaskWorkflow["attempts"][number];
type TaskCIFailure = TaskWorkflow["ci_failures"][number];

function taskAttemptLines(
  attempt: TaskAttempt,
  replaced: boolean,
  checkLogs: readonly string[]
): string[] {
  const definition = attempt.definition;
  const status = attempt.current ? "Current" : replaced ? "Replaced" : "Earlier";
  return [
    `  ${status} attempt ${attempt.id} on ${attempt.issue}`,
    `    Role ${orDash(definition.role)}, type ${orDash(definition.type)}, Plan model ${orDash(definition.model)}`,
    `    Team ${attempt.team_project ?? "-"} ${orDash(attempt.team_run)}, plan ${orDash(attempt.plan_id)} ${attempt.plan_source ?? ""}${attempt.plan_version === undefined ? "" : ` version ${attempt.plan_version}`}`,
    ...(attempt.started_at === undefined ? [] : [`    Attempt started ${attempt.started_at}`]),
    ...(attempt.pass_stands ? ["    Pass stands"] : []),
    ...(attempt.decision === "waiting" ? ["    Awaiting verification"] : []),
    ...(attempt.decision === "fail" ? ["    Failed"] : []),
    ...(attempt.delivered ? ["    Delivered"] : []),
    ...(attempt.fix_check ? [`    Fix of check ${quotedCheck(attempt.fix_check)}`] : []),
    ...checkLogs,
    ...attempt.inputs.map(
      (input) => `    ${input.attests ? "Attests" : "Needs"} attempt ${input.attempt}`
    ),
    ...attempt.launches.map((launch) => {
      const place = launch.placement;
      const checkout =
        place?.revision === undefined ? "" : ` at ${place.repository ?? ""} ${place.revision}`;
      const pull = place?.pull_request
        ? ` pull request ${place.repository}#${place.pull_request}`
        : "";
      const executionModel = launch.execution_model
        ? ` · Execution model ${attributeValueText("string", launch.execution_model)}`
        : "";
      const endTime = launch.ended_at
        ? `Ended ${launch.ended_at}`
        : launch.session && "End time unavailable";
      const ended = endTime ? ` · ${endTime}` : "";
      return `    Launch ${launch.number}${launch.retired ? " (retired)" : ""} agent ${orDash(launch.agent_key)} session ${orDash(launch.session)}${checkout}${pull}${executionModel}${ended}`;
    }),
    ...attempt.reports.flatMap((record) => {
      const label = record.status === "historical" ? "Historical" : record.status;
      const ratingReason = record.rating_reason ? ` ${oneLineJson(record.rating_reason)}` : "";
      return [
        `    ${label} report ${record.id} by ${record.session}: ${oneLineJson(record.summary)}`,
        ...(record.recorded_at ? [`      Recorded ${record.recorded_at}`] : []),
        ...(record.verdict ? [`      Verdict ${record.verdict}`] : []),
        ...(record.rating == null
          ? []
          : [`      Rating ${record.rating}/${LEGION_PLAN_RATING_MOST}${ratingReason}`]),
        ...(record.commit ? [`      Revision ${record.commit}`] : []),
        ...(record.pull_request
          ? [`      Pull request ${record.pull_request.repository}#${record.pull_request.number}`]
          : []),
        ...(record.reason ? [`      Reason ${oneLineJson(record.reason)}`] : []),
        ...(record.failed_tasks?.length
          ? [`      Failed tasks ${record.failed_tasks.join(", ")}`]
          : []),
        ...(record.handoff_id
          ? [`      Handoff ${record.handoff_id} version ${record.handoff_version}`]
          : []),
        ...(record.body ? [`      Evidence ${oneLineJson(record.body)}`] : []),
      ];
    }),
  ];
}

function checkLogLinesByFix(failures: readonly TaskCIFailure[]) {
  const logsByFix = new Map<string, string[]>();
  for (const failure of failures) {
    const href = failure.log_url == null ? undefined : httpUrl(failure.log_url)?.href;
    const check = `${quotedCheck(failure.check)} at ${failure.repository} ${failure.head}`;
    const line = href === undefined ? `    Check ${check}` : `    Check log ${check} · ${href}`;
    const logs = logsByFix.get(failure.fix);
    if (logs === undefined) logsByFix.set(failure.fix, [line]);
    else logs.push(line);
  }
  return logsByFix;
}

function planningCustodyLines(
  planning: IssuePlanningView,
  failures: readonly TaskCIFailure[] = []
): string[] {
  const replaced = new Set(planning.attempts.map((attempt) => attempt.previous_attempt));
  const logsByFix = checkLogLinesByFix(failures);
  return [
    `Planning ${planning.slot.key} · ${planningCustodyLabel(planning)}`,
    ...planning.attempts.flatMap((attempt) =>
      taskAttemptLines(attempt, replaced.has(attempt.id), logsByFix.get(attempt.id) ?? [])
    ),
  ];
}

function taskWorkflowLines(workflow: TaskWorkflow): string[] {
  const { plan } = workflow;
  const grouped = new Map<string, TaskAttempt[]>();
  for (const attempt of workflow.attempts) {
    const existing = grouped.get(attempt.task_key);
    if (existing === undefined) grouped.set(attempt.task_key, [attempt]);
    else existing.push(attempt);
  }
  const logsByFix = checkLogLinesByFix(workflow.ci_failures);
  const children = new Map(workflow.children?.map((entry) => [entry.task_key, entry]));
  return [
    `Selected ${plan.source} plan ${plan.id}${plan.version === null ? "" : ` version ${plan.version}`}`,
    ...workflow.tasks.flatMap((task) => {
      const attempts = grouped.get(task.key) ?? [];
      const replaced = new Set(attempts.map((row) => row.previous_attempt));
      const held =
        !task.cancelled &&
        !task.closed_at &&
        attempts.some((attempt) => attempt.id === task.attempt && attempt.current);
      const holdingState = held ? "Held" : "Unheld";
      const holder =
        held && task.team_run ? `Team ${task.team_project ?? ""} ${task.team_run}` : holdingState;
      const child = children.get(task.key);
      const childWorkflow = child?.workflow;
      const childIssue = child?.issue ?? childWorkflow?.issue;
      const cancelled = task.cancel_reason
        ? `  Cancelled · ${attributeValueText("string", task.cancel_reason)}`
        : "  Cancelled";
      return [
        `Task ${task.id} (${task.key}): ${holder}`,
        ...(task.cancelled ? [cancelled] : []),
        ...(task.archive
          ? [
              `  Retained ${task.archive.repository} tag ${task.archive.tag} at ${task.archive.commit}`,
            ]
          : []),
        ...(task.closed_at ? [`  Release closed ${task.closed_at}`] : []),
        ...(task.ready ? ["  Ready to take"] : []),
        ...(task.launch_ready ? ["  Ready to launch"] : []),
        ...(task.work_ready === true ? ["  Work ready"] : []),
        ...(task.awaiting_delivery === true ? ["  Awaiting delivery"] : []),
        ...(task.delegated_result
          ? [`  Verified child close · ${task.delegated_result.issue}`]
          : []),
        ...attempts.flatMap((attempt) =>
          taskAttemptLines(attempt, replaced.has(attempt.id), logsByFix.get(attempt.id) ?? [])
        ),
        ...(childIssue === undefined ? [] : [`  Child ${childIssue}`]),
        ...(childIssue === undefined || child?.planning == null
          ? []
          : planningCustodyLines(child.planning, childWorkflow?.ci_failures).map(
              (line) => `    ${line}`
            )),
        ...(childWorkflow == null
          ? []
          : taskWorkflowLines(childWorkflow).map((line) => `    ${line}`)),
      ];
    }),
    ...workflow.grants.map((grant) =>
      grant.team_run
        ? `Take ${grant.request_id} granted attempt ${grant.attempt} to team ${grant.team_run}`
        : `Granted attempt ${grant.attempt}`
    ),
    ...workflow.checks.flatMap((set) =>
      set.checks.map(
        (check) =>
          `Check ${check.id} at ${set.repository} ${set.head}: ${set.current ? check.state : "earlier evidence"}${check.reason ? ` (${check.reason})` : ""}`
      )
    ),
    ...workflow.pull_requests.map(
      (pull) =>
        `Pull request ${pull.repository}#${pull.number}: ${pull.state} at ${pull.head}${pull.merge ? ` merged revision ${pull.merge}` : ""}`
    ),
  ];
}

function verifiedCloseLines(close: VerifiedCloseState): string[] {
  const { disposition, request, state } = close;
  const closed = {
    verified: "Closed with verification",
    ordinary: "Closed without verification",
  } as const;
  const status = state === "open" ? "Open" : disposition === null ? "Closed" : closed[disposition];
  const lines = [
    `Verified close · ${status} · revision ${close.revision}`,
    ...close.blockers.map(({ rule, count, keys }) => {
      const shownKeys = keys.map((key) => attributeValueText("string", key)).join(", ");
      return [`  Current blocker ${rule}`, `count ${count}`, shownKeys].filter(Boolean).join(" · ");
    }),
  ];
  if (request === null) return lines;
  const outcomes = {
    refused: "Refused",
    closed: "Accepted",
    already_closed: "Accepted (already closed)",
  } as const;
  const actorKind = attributeValueText("string", request.actor.kind);
  const actorID = attributeValueText("string", request.actor.id);
  lines.push(
    [
      `Latest close request ${request.request_id}`,
      outcomes[request.outcome],
      `actor ${actorKind} ${actorID}`,
      `revision ${request.revision} (expected ${request.expected_revision})`,
      request.answered_at,
      request.code,
      request.reason === "" ? "" : attributeValueText("string", request.reason),
    ]
      .filter(Boolean)
      .join(" · ")
  );
  return lines;
}

export async function stepsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, issue } = context;
  const read = await client.listSteps(issue());
  const close = await client.getVerifiedClose(read.issue).catch(() => undefined);
  const tasks = (read.tasks ?? []).map((task) => ({ ...task, steps: task.steps ?? [] }));
  const records = tasks.flatMap((task) => task.steps);
  const lines = tasks.flatMap((task) => {
    const runs = task.steps.map(stepLine);
    const planned = task.planned ?? [];
    if (planned.length === 0) return runs;
    return [taskLine(task.task, task.needs ?? null, planned), ...runs];
  });
  const workflow = read.task_workflow;
  const planning = read.planning;
  const hasLegacySteps =
    records.length > 0 || tasks.some((task) => (task.planned?.length ?? 0) > 0);
  const planningLines =
    planning == null || hasLegacySteps ? [] : planningCustodyLines(planning, workflow?.ci_failures);
  let heading = `${read.issue}: ${records.length} steps in ${tasks.length} tasks`;
  if (records.length === 0 && workflow != null) {
    heading = `${read.issue}: ${workflow.attempts.length} attempts in ${workflow.tasks.length} tasks`;
  } else if (planningLines.length > 0) {
    heading = `${read.issue}: planning`;
  }
  const closeLines =
    workflow == null || close === null
      ? []
      : close === undefined
        ? ["Verified close is unavailable."]
        : verifiedCloseLines(close);
  return {
    text: [
      heading,
      ...variantLines(records),
      ...lines,
      ...planningLines,
      ...closeLines,
      ...(workflow?.parent == null ? [] : [`Parent ${workflow.parent.issue}`]),
      ...(workflow == null ? [] : taskWorkflowLines(workflow)),
    ].join("\n"),
    details: {
      issue: read.issue,
      tasks,
      ...(workflow == null ? {} : { task_workflow: workflow }),
      ...(planning == null ? {} : { planning }),
      ...(close == null ? {} : { verified_close: close }),
    },
  };
}
