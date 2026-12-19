import type {
  FinishedIssue,
  PlanRating,
  PlanRecord,
  SetModelSteps,
} from "@legion/contracts/dispatch-api";
import { DISPATCH_PLANS_DEFAULT_COUNT } from "@legion/contracts/dispatch-tools";
import { LEGION_PLAN_RATING_MOST } from "@legion/contracts/legion-roles";
import { leftOutWords, orLeftOut } from "./as-of";
import type { CommandContext, DispatchToolResult } from "./context";
import { optionalString, stringArg } from "./context";
import { oneLineJson } from "./one-line-json";

/** The plan an issue's newest run ran from: its source, how many tasks it has and the steps of the
 *  first, `none` for an issue with no plan, or the words for a plan the answer left out. */
function planText(plan: PlanRecord | null | undefined): string {
  if (plan === undefined) return `plan ${leftOutWords(undefined)}`;
  if (plan === null) return "plan none";
  const tasks = plan.tasks ?? [];
  const first = tasks[0]?.steps ?? [];
  return `plan ${plan.source} (${tasks.length} tasks: ${first.length === 0 ? "-" : first.join(" ")})`;
}

/** Each retro's rating out of the most of the contract's scale (`LEGION_PLAN_RATING_MOST`) with its
 *  reason, in the order the retros ran, or the words for ratings the answer left out. The reason
 *  is a JSON string with no line break in it, so a quotation mark or a line break of any kind in
 *  the reason keeps the issue on one line. */
function ratingsText(ratings: readonly PlanRating[] | null | undefined): string {
  if (ratings === undefined) return `ratings ${leftOutWords(undefined)}`;
  if (ratings === null || ratings.length === 0) return "ratings none";
  return `ratings ${ratings.map((rating) => `${rating.rating}/${LEGION_PLAN_RATING_MOST} ${oneLineJson(rating.reason)}`).join(", ")}`;
}

/** The issue's time in whole hours and the minutes left, rounded down, `-` where Dispatch counts
 *  none: it knows no start of the issue, or no end, or the latest end is before the earliest
 *  start; or the words for a time the answer left out. */
function timeText(seconds: number | null | undefined): string {
  if (seconds === undefined) return `time ${leftOutWords(undefined)}`;
  if (seconds === null) return "time -";
  const minutes = Math.floor(seconds / 60);
  return `time ${Math.floor(minutes / 60)}h${minutes % 60}m`;
}

/** The issue's step records that name an agent, counted against the model each one's role was
 *  set to: on it alone, off it, and unknown, which is every other. A Dispatch older than these
 *  counts sends none, so the type's required field can be absent, and each count prints `-`. */
function setModelStepsText(counts: SetModelSteps | undefined): string {
  if (counts === undefined) return "on set model - off - unknown -";
  return `on set model ${counts.on} off ${counts.off} unknown ${counts.unknown}`;
}

/** One finished issue: its close, plan, ratings, time, failed steps, its step records counted
 *  against their set model and its count of fixes, and last the experiment a draw put it in with
 *  the variant drawn, where its newest run's records name one. A Dispatch older than those two
 *  fields answers an issue without them, which names none either.
 *
 *  An answer built for an earlier time than the read's own (the skill-scenario rig's replay of a
 *  case) leaves out a member whose value at that time it cannot give, as an answer at a cut does,
 *  so the plan, the ratings, the time and the count of failed steps each print the words for a
 *  member left out (`leftOutWords`) where the answer does not carry it; each other member already
 *  reads its absence as a Dispatch older than it. */
function issueLine(issue: FinishedIssue): string {
  // A Dispatch older than the count of fixes answers no `fixes` at all, which the read's
  // generated type does not admit, so the count is read as it may arrive: the pair is left out
  // where none came, rather than printed against a value no Dispatch answered. A count of 0 is a
  // count, and prints. The members an answer can leave out are read the same way.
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

/** `dispatch plans`: finished issues of a project with their plan, their ratings, their time, their
 *  count of failed steps, their step records counted against their set model, their count of fixes
 *  and their variant, newest close first, as Dispatch lists them. With no `since`, the newest
 *  DISPATCH_PLANS_DEFAULT_COUNT that have a plan or a rating, which Dispatch keeps and counts
 *  (`planned_or_rated` and `limit`), under a header that counts them and every finished issue; with
 *  `since`, every finished issue of the window, so that read sends neither. A blank `since`, or one
 *  of spaces alone, is no `since`: Dispatch reads `since=` as no bound, so it would print every
 *  finished issue of the project. */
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
  // What an owner can learn from: an issue that ran from a plan, or that a retro rated. Dispatch
  // answers only those, at most the limit, with both counts; one built before planned_or_rated and
  // limit leaves both out and answers every finished issue with no count, so the command keeps and
  // counts the issues itself, and each step below keeps all of an answer that is already kept.
  const planned = finished.filter(
    (issue) => issue.plan !== null || (issue.ratings ?? []).length > 0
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
