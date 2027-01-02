import {
  type DispatchToolSpec,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
  reviewValidation,
} from "./shared";

export function dispatch_review() {
  return {
    name: "dispatch_review",
    order: 3100,
    example: { issue: "DSP-1", version: 2, verdict: "approved" },
    description:
      "Record a person's approval of a document or their request for changes. If an approval ask is open, read every document version on it before submitting a verdict. " +
      "That verdict answers the ask and applies to every document version it names. The result shows only the selected document's review. " +
      "Read the result for the recorded verdict. Use dispatch doc-read to check whether an approval still applies to the current text.\n\n" +
      "Use a person's credential with approve permission. For SIGN_IN_REQUIRED or OAUTH_SCOPE_REQUIRED, sign in with the required permission. " +
      "On a box, use agent-secrets login --approve and have the person confirm approve in Dispatch. " +
      "Other box sign-ins use the credential broker. If it refuses approve with invalid_request, no review reaches Dispatch. " +
      "If this Dispatch build lacks versioned reviews, it records nothing. Check its build at /healthz. " +
      OWNER_REFERENCE,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe(
          "Document artifact id, slug, or filename; the issue's spec by default. Required with project."
        )
        .optional(),
      version: z
        .number({ int: true, min: 1 })
        .describe(
          "Name the version you read. Use the requested version if an approval ask is open, otherwise the latest settled version. On REVIEW_VERSION_MOVED, read the version Dispatch names before reviewing it."
        ),
      verdict: z
        .enum(["approved", "changes_requested"])
        .describe("Choose approved or changes_requested. For changes_requested, give a reason."),
      reason: z
        .string()
        .describe(
          "What must change before the document can be approved. changes_requested requires it; an approval may carry one."
        )
        .optional(),
    }),
    validation: reviewValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
