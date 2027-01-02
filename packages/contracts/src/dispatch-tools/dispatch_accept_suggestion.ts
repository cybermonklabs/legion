import { COMMENT_ARGUMENT, type DispatchToolSpec, SUGGESTION_DECISION_RULE } from "./shared";

export function dispatch_accept_suggestion() {
  return {
    name: "dispatch_accept_suggestion",
    order: 1700,
    example: { comment: "01234567-0000-4000-8000-000000000001" },
    description:
      "Apply the suggested replacement and resolve its thread. Dispatch saves a new document version named after the suggestion. " +
      "The output gives the changed sentence as it reads after the accept, and the number of the newest version from before it. " +
      `${SUGGESTION_DECISION_RULE} A successful accept can warn that the replacement is missing or unconfirmed. Reread the document instead of accepting again.`,
    arguments: (z) => ({
      comment: z.string().describe(COMMENT_ARGUMENT),
    }),
    strict: true,
  } as const satisfies DispatchToolSpec;
}
