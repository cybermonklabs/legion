import {
  BODY_BLOCK_RULE,
  type DispatchToolSpec,
  MESSAGE_ARGUMENT,
  MESSAGE_IS_A_COMMENT,
} from "./shared";

export function dispatch_edit_message() {
  return {
    name: "dispatch_edit_message",
    order: 2200,
    example: {
      message: "01234567-0000-4000-8000-000000000001",
      body: "Corrected: the export runs at 02:00 UTC, not 02:00 local.",
    },
    description:
      "Correct an issue message you wrote, even on a closed issue. Use dispatch comment --reply-to for a new point. " +
      "The edit keeps the message's ID and thread but can remove blocks earlier replies reference. Dispatch refuses edits to deleted messages. " +
      "Use dispatch read --ref dispatch://KEY/message/<id> --history for earlier bodies, who replaced them, and when. " +
      `${MESSAGE_IS_A_COMMENT} dispatch edit-comment --comment <id> edits it too.`,
    arguments: (z) => ({
      message: z.string().describe(MESSAGE_ARGUMENT),
      body: z.string().describe(`Supply the entire replacement body. ${BODY_BLOCK_RULE}`),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
