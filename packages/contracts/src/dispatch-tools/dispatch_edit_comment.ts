import { BODY_BLOCK_RULE, COMMENT_ARGUMENT, type DispatchToolSpec } from "./shared";

export function dispatch_edit_comment() {
  return {
    name: "dispatch_edit_comment",
    order: 1900,
    example: {
      comment: "01234567-0000-4000-8000-000000000001",
      body: "Corrected: the retry window is 72 hours, not 24.",
    },
    description:
      "Correct a comment you wrote, even on a closed issue. For a suggestion, this changes its rationale, not its replacement. " +
      "Use dispatch comment --reply-to for a new point. The edit keeps the ID, thread, and anchor. Dispatch refuses edits to deleted comments. " +
      "Use dispatch read --ref <comment reference> --history for earlier bodies, who replaced them, and when.",
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
      body: z.string().describe(`Supply the entire replacement body. ${BODY_BLOCK_RULE}`),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
