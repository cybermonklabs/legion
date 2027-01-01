import { LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST } from "../legion-roles";
import {
  DISPATCH_PLANS_DEFAULT_COUNT,
  type DispatchToolSpec,
  projectKeyValidation,
} from "./shared";

export function dispatch_plans() {
  return {
    name: "dispatch_plans",
    order: 6300,
    example: { project: "INFRA" },
    description:
      "Read how the plans of a project's finished issues went, most recently closed first. An issue is finished when Dispatch closes it as done. " +
      "Each line lists the plan from the newest run, ratings, time, failed steps, model counts and CI fixes when available. " +
      "It also names the experiment and variant if the newest run names them. " +
      "\n\nThe plan uses Legion's default steps (`default`) or the issue owner's plan (`owner`). " +
      "The report shows the number of tasks and the first task's steps. " +
      `Each retrospective rates the plan from ${LEGION_PLAN_RATING_LEAST} (cost the work) to ${LEGION_PLAN_RATING_MOST} (fit the work). ` +
      "Ratings appear in run order with their reasons. Time spans the first step's start to the last end, rounded down to minutes. " +
      "Failed steps count failed attempts, excluding retrospectives and merges. Fixes count attempts to fix a failed CI check. " +
      "The report prints `plan none`, `ratings none` or `time -` if it lacks that information. " +
      "\n\nModel counts include only records with an agent. " +
      "With a configured model and known call counts, `on set model` means no other model answered. `off` means another model answered. " +
      "`unknown` means the record lacks the configured model or known counts. " +
      "An older server can omit the fix count or show `-` for model counts.",
    arguments: (z) => ({
      project: z.string().describe("Project key whose finished issues to list, such as INFRA."),
      since: z
        .string()
        .describe(
          `Include all finished issues closed at or after this RFC 3339 time. Omit to see up to ${DISPATCH_PLANS_DEFAULT_COUNT} of the newest with a plan or rating.`
        )
        .optional(),
      until: z
        .string()
        .describe("Optional RFC 3339 time; only issues closed before it.")
        .optional(),
    }),
    validation: projectKeyValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
