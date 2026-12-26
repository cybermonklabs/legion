import type { FinishedIssue, PlanRating, PlanRecord, SetModelSteps } from "@legion/contracts";
import { DISPATCH_PLANS_DEFAULT_COUNT, LEGION_PLAN_RATING_MOST } from "@legion/contracts";
import { leftOutWords, orLeftOut } from "./as-of";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalString, stringArg } from "./context";
import { oneLineJson } from "./one-line-json";

function planText(plan: PlanRecord | null | undefined): string {
  if (plan === undefined) return `plan ${leftOutWords(undefined)}`;
  if (plan === null) return "plan none";
  const tasks = plan.tasks ?? [];
  const roles = tasks.flatMap((task) => (task.role ? [`${task.id}:${task.role}`] : []));
  const steps = tasks[0]?.steps ?? [];
  const work = roles.length > 0 ? roles : steps;
  return `plan ${plan.source} (${tasks.length} tasks: ${work.length === 0 ? "-" : work.join(" ")})`;
}

function ratingsText(ratings: readonly PlanRating[] | null | undefined): string {
  if (ratings === undefined) return `ratings ${leftOutWords(undefined)}`;
  if (ratings === null || ratings.length === 0) return "ratings none";
  return `ratings ${ratings.map((rating) => `${rating.rating}/${LEGION_PLAN_RATING_MOST} ${oneLineJson(rating.reason)}`).join(", ")}`;
}

function timeText(seconds: number | null | undefined): string {
  if (seconds === undefined) return `time ${leftOutWords(undefined)}`;
  if (seconds === null) return "time -";
  const minutes = Math.floor(seconds / 60);
  return `time ${Math.floor(minutes / 60)}h${minutes % 60}m`;
}

function setModelStepsText(counts: SetModelSteps | undefined): string {
  if (counts === undefined) return "on set model - off - unknown -";
  return `on set model ${counts.on} off ${counts.off} unknown ${counts.unknown}`;
}

function issueLine(issue: FinishedIssue): string {
  const fixes: number | undefined = issue.fixes;
  const ratings: readonly PlanRating[] | null | undefined = issue.ratings;
  const seconds: number | null | undefined = issue.duration_seconds;
  const failed: number | undefined = issue.failed_steps;
  const plans = issue.plans ?? (issue.plan ? [issue.plan] : []);
  const taskForm = plans.some((plan) => plan.tasks?.some((task) => task.role));
  const selection = taskForm
    ? plans
        .map((plan) => {
          const version = plan.version == null ? "" : ` version ${plan.version}`;
          return `run ${plan.generation} ${planText(plan)}${version}`;
        })
        .join(" | ")
    : planText(issue.plan);
  return [
    issue.issue,
    "closed",
    issue.closed_at,
    selection,
    ratingsText(ratings),
    timeText(seconds),
    ...(taskForm && issue.attempts !== undefined ? ["attempts", issue.attempts] : []),
    ...(taskForm && issue.failures !== undefined
      ? ["failures", issue.failures]
      : ["failed steps", orLeftOut(failed, undefined)]),
    setModelStepsText(issue.set_model_steps),
    ...(fixes === undefined ? [] : ["fixes", fixes]),
    ...(issue.experiment == null || issue.variant == null
      ? []
      : [`variant ${issue.experiment}/${issue.variant}`]),
  ].join(" ");
}

export async function plansCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  const given = optionalString(args, "since");
  const since = given?.trim() === "" ? undefined : given;
  const until = optionalString(args, "until");
  if (since !== undefined) {
    const read = await client.listProjectPlans(project, { since, until });
    const finished = read.issues ?? [];
    return {
      text: [
        `${read.project}: ${finished.length} finished issues`,
        ...finished.map(issueLine),
      ].join("\n"),
      details: { project: read.project, issues: finished },
    };
  }
  const read = await client.listProjectPlans(project, {
    until,
    planned_or_rated: true,
    limit: DISPATCH_PLANS_DEFAULT_COUNT,
  });
  const finished = read.issues ?? [];
  const planned = finished.filter(
    (issue) =>
      (issue.plans ?? []).length > 0 || issue.plan !== null || (issue.ratings ?? []).length > 0
  );
  const listed = planned.slice(0, DISPATCH_PLANS_DEFAULT_COUNT);
  const header =
    `${read.project}: ${listed.length} of ${read.total ?? planned.length} finished issues with a plan or a rating; ` +
    `${read.finished_total ?? finished.length} finished in all; --since <RFC 3339 time> prints every finished issue closed since then`;
  return {
    text: [header, ...listed.map(issueLine)].join("\n"),
    details: { project: read.project, issues: listed },
  };
}
