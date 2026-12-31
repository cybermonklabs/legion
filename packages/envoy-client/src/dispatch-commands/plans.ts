import { DISPATCH_PLANS_DEFAULT_COUNT, LEGION_PLAN_RATING_MOST } from "@legion/contracts";
import type {
  FinishedIssue,
  PlanRating,
  PlanRecord,
  SetModelSteps,
} from "@legion/contracts/dispatch-api-v2";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { leftOutWords, orLeftOut } from "./as-of";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalString, stringArg } from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { oneLineJson } from "./one-line-json";

function planText(plan: PlanRecord | null | undefined): string {
  if (plan === undefined) return `plan ${leftOutWords(undefined)}`;
  if (plan === null) return "plan none";
  const tasks = plan.tasks ?? [];
  const first = tasks[0]?.steps ?? [];
  return `plan ${plan.source} (${tasks.length} tasks: ${first.length === 0 ? "-" : first.join(" ")})`;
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
  const plan: PlanRecord | null | undefined = issue.plan;
  const ratings: readonly PlanRating[] | null | undefined = issue.ratings;
  const seconds: number | null | undefined = issue.duration_seconds;
  const failed: number | undefined = issue.failed_steps;
  return [
    issue.issue,
    "closed",
    issue.closed_at,
    planText(plan),
    ratingsText(ratings),
    timeText(seconds),
    "failed steps",
    orLeftOut(failed, undefined),
    setModelStepsText(issue.set_model_steps),
    ...(fixes === undefined ? [] : ["fixes", fixes]),
    ...(issue.experiment == null || issue.variant == null
      ? []
      : [`variant ${issue.experiment}/${issue.variant}`]),
  ].join(" ");
}

function givenTime(args: CommandContext["args"], name: string): string | undefined {
  const given = goTrimSpace(optionalString(args, name) ?? "");
  return given === "" ? undefined : given;
}

export async function plansCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = stringArg(args, "project");
  const from = givenTime(args, "since");
  const to = givenTime(args, "until");
  try {
    if (from !== undefined) {
      const finished = await client.listFinishedIssues(project, { from, to });
      return {
        text: [`${project}: ${finished.length} finished issues`, ...finished.map(issueLine)].join(
          "\n"
        ),
        details: { project, issues: finished },
      };
    }
    const [planned, all] = await Promise.all([
      client.listFinishedIssuePage(project, {
        to,
        planned_or_rated: true,
        limit: DISPATCH_PLANS_DEFAULT_COUNT,
      }),
      client.listFinishedIssuePage(project, { to, limit: 1 }),
    ]);
    const listed = planned.items ?? [];
    const total: number | undefined = planned.total;
    const header =
      `${project}: ${listed.length} of ${orLeftOut(total, undefined)} finished issues with a plan or a rating; ` +
      `${all.total} finished in all; --since <RFC 3339 time> prints every finished issue closed since then`;
    return {
      text: [header, ...listed.map(issueLine)].join("\n"),
      details: { project, issues: listed },
    };
  } catch (error) {
    if (!dispatchAnswered(error, 400)) throw error;
    throw refusalWithCode(error, "from is the value of --since, to the value of --until");
  }
}
