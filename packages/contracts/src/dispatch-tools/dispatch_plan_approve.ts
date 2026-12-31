import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export function dispatch_plan_approve() {
  return {
    name: "dispatch_plan_approve",
    order: 2900,
    example: { issue: "DSP-1", version: 2 },
    description:
      "Record the plan review's approval of an issue's plan at the version it reviewed. " +
      "Use this command instead of asking a person to approve the plan. Dispatch refuses request-approval on a plan with PLAN_APPROVED_BY_REVIEW. " +
      "A later plan version makes this approval stale. Read `Approval:` with dispatch doc-read. " +
      "Run the plan review again if the current plan lacks approval. In Legion, skill://legion-plan-review says which reviewers to call. " +
      "On NOT_PLAN_DOCUMENT, select the issue's Plan document. On INVALID_REVIEW, check that the version exists and matches the review. " +
      ISSUE_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      artifact: z
        .string()
        .describe("Plan document ID, slug or filename. The issue's Plan document is the default.")
        .optional(),
      version: z.number({ int: true, min: 1 }).describe("The plan version the review approved."),
    }),
  } as const satisfies DispatchToolSpec;
}
