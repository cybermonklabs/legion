import { COMMENT_ARGUMENT, type DispatchToolSpec, SUGGESTION_DECISION_RULE } from "./shared";

export function dispatch_reject_suggestion() {
  return {
    name: "dispatch_reject_suggestion",
    order: 1800,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "Reject the suggested replacement and resolve its thread. The document keeps the original text. " +
      SUGGESTION_DECISION_RULE +
      " The command holds the rejection to the document it reads just before the write. " +
      "On PRECONDITION_FAILED or EDIT_LOST_TO_CONCURRENT_CHANGE, nothing changed. Read the document and run the same command again.",
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
