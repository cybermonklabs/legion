import {
  DISPATCH_HANDOFF_BODY_MAX,
  type DispatchToolSpec,
  handoffValidation,
  ISSUE_REFERENCE,
} from "./shared";

export function dispatch_handoff_write() {
  return {
    name: "dispatch_handoff_write",
    order: 6000,
    example: {
      issue: "DSP-1",
      phase: "implement",
      body: '{"head":"0123456789abcdef0123456789abcdef01234567","note":"Run the checks with bun test src/x.test.ts in packages/x."}',
    },
    description:
      "Record a handoff for one phase of an open issue. " +
      "Each write creates the next version for that phase with you as its writer and keeps older versions. " +
      "Use dispatch handoff-read to retrieve any version. " +
      "For ISSUE_CLOSED, use handoff-read to check for a saved handoff. For REQUEST_TOO_LARGE, shorten the body.",
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE),
      phase: z
        .string()
        .describe(
          "Phase this handoff ends, such as implement. Use a lowercase letter followed by up to 31 lowercase letters, digits or hyphens."
        ),
      body: z
        .string({ min: 1 })
        .describe(
          `One JSON object, up to ${DISPATCH_HANDOFF_BODY_MAX} bytes. Keep the body file outside your workspace and pass --body-file <path>. Use --body-file - for standard input. Dispatch converts CRLF and lone CR in whitespace to line feeds and keeps the other bytes.`
        ),
    }),
    validation: handoffValidation,
    strict: true,
  } as const satisfies DispatchToolSpec;
}
