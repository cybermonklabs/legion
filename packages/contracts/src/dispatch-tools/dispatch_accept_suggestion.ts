import { COMMENT_ARGUMENT, type DispatchToolSpec, SUGGESTION_DECISION_RULE } from "./shared";

export const dispatch_accept_suggestion = {
  name: "dispatch_accept_suggestion",
  order: 1700,
  example: { comment: "01234567-0000-4000-8000-000000000001" },
  description:
    "Accept a suggestion made with dispatch suggest: Dispatch writes its replacement in place " +
    "of the quoted text, as a new version of the document named after the suggestion, and " +
    `resolves its thread, as this session's write. ${SUGGESTION_DECISION_RULE} The result ` +
    "says so when a change made at the same time has already taken the accepted text out of " +
    "the live document.",
  arguments: (z) => ({
    comment: z.string().describe(COMMENT_ARGUMENT),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
