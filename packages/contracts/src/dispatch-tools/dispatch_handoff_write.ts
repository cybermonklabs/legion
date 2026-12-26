import {
  DISPATCH_HANDOFF_BODY_MAX,
  type DispatchToolSpec,
  handoffValidation,
  ISSUE_REFERENCE,
} from "./shared";

export const dispatch_handoff_write = {
  name: "dispatch_handoff_write",
  order: 6000,
  example: {
    issue: "DSP-1",
    phase: "implement",
    body: '{"head":"0123456789abcdef0123456789abcdef01234567","note":"Run the checks with bun test src/x.test.ts in packages/x."}',
  },
  description:
    "Record this session's handoff for one phase of an issue: the body, one JSON object, is " +
    "stored on the issue as sent with each CR LF and lone CR of its whitespace written as a line " +
    "feed, under this session, and read back byte for byte as stored. Each " +
    "write is the next version (1, 2, ...) of that phase's handoff; earlier versions stay. Write " +
    "the body to a file outside your workspace and pass it with --body-file (- reads stdin). A " +
    "closed issue refuses it with 409 ISSUE_CLOSED, and a body over " +
    `${DISPATCH_HANDOFF_BODY_MAX} bytes with 413 CAP_EXCEEDED. Read it back with dispatch ` +
    `handoff-read. ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
    phase: z
      .string()
      .describe(
        "The phase the handoff ends: a lowercase slug such as plan, implement, test or review."
      ),
    body: z
      .string({ min: 1 })
      .describe(
        `The handoff: one JSON object, at most ${DISPATCH_HANDOFF_BODY_MAX} bytes, stored as sent with each CR LF and lone CR of its whitespace written as a line feed, and read back as stored.`
      ),
  }),
  validation: handoffValidation,
  strict: true,
} as const satisfies DispatchToolSpec;
