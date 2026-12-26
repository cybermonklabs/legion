import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const dispatch_plan_approve = {
  name: "dispatch_plan_approve",
  order: 2900,
  example: { issue: "DSP-1", version: 2 },
  description:
    "Record the plan review's approval of one version of an issue's plan. A later version makes " +
    "the recorded approval stale. In Legion, skill://legion-plan-review says which reviewers to " +
    "call again. Dispatch refuses dispatch request-approval on a plan with 409 PLAN_APPROVED_BY_REVIEW. " +
    "No plan approval reaches a person's Inbox. Refused 409 NOT_PLAN_DOCUMENT on any other " +
    "document, including the issue's spec, and 400 INVALID_REVIEW for a version the plan does not have. " +
    ISSUE_REFERENCE,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    artifact: z
      .string()
      .describe("Plan document artifact id, slug, or filename; the issue's plan.md by default.")
      .optional(),
    version: z.number({ int: true, min: 1 }).describe("The plan version the review approved."),
  }),
} as const satisfies DispatchToolSpec;
