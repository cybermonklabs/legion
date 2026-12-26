import { COMMENT_ARGUMENT, type DispatchToolSpec, SUGGESTION_DECISION_RULE } from "./shared";

export const dispatch_reject_suggestion = {
  name: "dispatch_reject_suggestion",
  order: 1800,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Reject a suggestion made with dispatch suggest: Dispatch takes it out of the document, " +
    "which keeps the text the suggestion would have replaced, and resolves its thread, as this " +
    `session's write. ${SUGGESTION_DECISION_RULE}`,
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
