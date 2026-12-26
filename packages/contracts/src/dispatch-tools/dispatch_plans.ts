import { LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST } from "../legion-roles";
import {
  DISPATCH_PLANS_DEFAULT_COUNT,
  type DispatchToolSpec,
  projectKeyValidation,
} from "./shared";

export const dispatch_plans = {
  name: "dispatch_plans",
  order: 6300,
  example: { project: "INFRA" },
  description:
    "Print finished issues of a project, newest close first, with the plan Legion ran each " +
    "from, the rating each retro gave that plan with its reason, its time, its count of " +
    "failed steps, its count of fixes, and the experiment and the variant it was drawn into, " +
    "where its records name one. An issue is finished when its status is done and Dispatch " +
    "closed it. With " +
    `no since, it prints the ${DISPATCH_PLANS_DEFAULT_COUNT} newest finished issues that have a plan or a rating, under the ` +
    "first line `<PROJECT>: <n> of <m> finished issues with a plan or a rating; <total> finished " +
    "in all; --since <RFC 3339 time> prints every finished issue closed since then`. With since, " +
    "it prints every finished issue closed in the window, under the first line `<PROJECT>: <n> " +
    "finished issues`. Then each issue prints one line: `<KEY> " +
    "closed <closed_at> plan <source> (<n> tasks: <steps of the first task>) ratings " +
    `<rating>/${LEGION_PLAN_RATING_MOST} "<reason>"[, <rating>/${LEGION_PLAN_RATING_MOST} "<reason>" ...] time <h>h<m>m failed steps <n> on set model <n> off <n> unknown <n> fixes <n>[ variant <experiment>/<variant>]\`. ` +
    "The line ends with variant <experiment>/<variant> where the records of the issue's " +
    "newest run name an experiment, and at fixes <n> where they name none. A Dispatch " +
    "server older than the count of fixes sends no fixes, and the line then leaves fixes " +
    "<n> out, so it ends at unknown <n> where the records name no experiment. " +
    "source is default (Legion's default steps) or owner (the plan the issue's owner wrote), " +
    `and the plan is the one of the issue's newest run. A rating is ${LEGION_PLAN_RATING_LEAST} (the plan cost the ` +
    `work) to ${LEGION_PLAN_RATING_MOST} (the plan fit the work), one for each retro in the order the retros ran, and ` +
    "its reason prints as a JSON string. time runs from the first start of the issue's steps " +
    "to the last end, in whole hours and minutes rounded down. failed steps counts the runs " +
    "of a step that failed, retros and merges left out, and fixes counts the runs of a step " +
    "that ran as a fix of a failed CI check. on set model counts the issue's step " +
    "records that name an agent and a set model, know their counts and name no other model. " +
    "off counts the records with an agent that name a set model, know their counts and name " +
    "another model. unknown counts every other step record that names an agent. Each of the " +
    "three prints - where the Dispatch server is older than these counts. An issue with no " +
    "plan prints plan none, one with no rating prints ratings none, and one whose time is not " +
    "known prints time -: an issue Legion never ran prints all three. since and until, each an " +
    "RFC 3339 time, keep the issues closed at or after since and before until.",
  arguments: (z) => ({
    project: z.string().describe("Project key whose finished issues to list, such as INFRA."),
    since: z
      .string()
      .describe(
        `Optional RFC 3339 time; every finished issue closed at or after it. Without it, the ${DISPATCH_PLANS_DEFAULT_COUNT} newest with a plan or a rating.`
      )
      .optional(),
    until: z.string().describe("Optional RFC 3339 time; only issues closed before it.").optional(),
  }),
  validation: projectKeyValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
